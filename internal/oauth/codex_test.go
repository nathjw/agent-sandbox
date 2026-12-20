package oauth

import (
	"asb/internal/secrets"
	"asb/internal/state"

	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeCodexAuth(t *testing.T, path string, exp int64, refresh string) string {
	t.Helper()
	payload := fmt.Sprintf(`{"exp":%d,"https://api.openai.com/auth":{"chatgpt_plan_type":"plus"}}`, exp)
	access := "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".signature"
	body := fmt.Sprintf(`{"auth_mode":"chatgpt","tokens":{"id_token":"private-id","access_token":%q,"refresh_token":%q,"account_id":"workspace","login_owner_id":"private-owner"}}`, access, refresh)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return access
}

func TestCodexLinkedLogin(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	m := testManager(t, Codex())
	for _, bad := range []string{`{"auth_mode":"apikey","OPENAI_API_KEY":"secret"}`, `{"tokens":{"account_id":"account","access_token":"malformed","refresh_token":"secret"}}`, "invalid json secret"} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if err := m.LinkNative(dir); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid input accepted or leaked")
		}
	}
	exp := time.Now().Add(time.Hour).Unix()
	access := writeCodexAuth(t, path, exp, "private-refresh")
	if err := m.LinkNative(dir); err != nil {
		t.Fatal(err)
	}
	first, err := m.Load()
	if err != nil || first.ExpiresAt != exp*1000 || first.SubscriptionType != "plus" {
		t.Fatal("missing expiry or plan")
	}
	body, err := CodexSandboxCredentials(*first)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), access) || strings.Contains(string(body), "private") || !strings.Contains(string(body), "workspace") {
		t.Fatal("sandbox login leaks secrets or lacks account routing")
	}
	next := writeCodexAuth(t, path, exp+120, "rotated-refresh")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+next || r.Header.Get("ChatGPT-Account-Id") != "workspace" || r.Header.Get("anthropic-beta") != "" {
			t.Error("check uses stale or incorrect credentials")
		}
	}))
	defer server.Close()
	m.Provider.ProfileURL = server.URL
	latest, err := m.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rotated, _ := CodexSandboxCredentials(*latest)
	if string(body) != string(rotated) {
		t.Fatal("token rotation changes placeholders")
	}
	if err := m.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCodexCredentials(dir); err != nil {
		t.Fatal("logout modifies host auth.json")
	}
}

func TestCodexNativeLoginAndRenewal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture requires Unix")
	}
	dir := t.TempDir()
	t.Setenv("FIXTURE", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OPENAI_API_KEY", "unrelated-key")
	writeCodexAuth(t, filepath.Join(dir, "initial"), 1, "private-refresh")
	access := writeCodexAuth(t, filepath.Join(dir, "rotated"), time.Now().Add(time.Hour).Unix(), "rotated-refresh")
	script := `#!/bin/sh
set -eu
test -z "${OPENAI_API_KEY+x}"
test "$CODEX_HOME" -ef .
case "$1" in
login) cp "$FIXTURE/initial" auth.json ;;
app-server)
 grep -q private-owner auth.json
 read -r init
 echo '{"id":1,"result":{}}'
 read -r ready
 read -r request
 echo "$request" | grep -q '"refreshToken":true'
 echo '{"method":"account/updated"}'
 case "$MODE" in
 revoked) echo '{"id":2,"error":{"message":"invalid_grant sensitive"}}' ;;
 offline) echo '{"id":2,"error":{"message":"offline sensitive"}}' ;;
 rotated) cp "$FIXTURE/rotated" auth.json; echo '{"id":2,"error":{"message":"routing failed"}}' ;;
 ok) cp "$FIXTURE/rotated" auth.json; echo '{"id":2,"result":{"account":{"type":"chatgpt"}}}' ;;
 esac ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ok", "rotated", "revoked", "offline"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MODE", mode)
			m := testManager(t, Codex())
			if err := m.Login(context.Background(), nil, nil); err != nil {
				t.Fatal(err)
			}
			_, err := m.Access(context.Background())
			if mode == "revoked" || mode == "offline" {
				if err == nil || errors.Is(err, ErrReauthRequired) != (mode == "revoked") || strings.Contains(err.Error(), "sensitive") {
					t.Fatalf("unsafe or incorrect renewal error: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			saved, err := m.Load()
			if err != nil || saved == nil {
				t.Fatal("missing encrypted login")
			}
			if (mode == "ok" || mode == "rotated") && (saved.AccessToken != access || saved.RefreshToken != "rotated-refresh" || !json.Valid(saved.CodexAuth)) {
				t.Fatal("rotation lost")
			}
			if dirs, _ := filepath.Glob(filepath.Join(m.Root, "oauth", "codex-*")); len(dirs) != 0 {
				t.Fatal("temporary Codex home left behind")
			}
		})
	}
}

func TestCodexPreservesCustomSecret(t *testing.T) {
	m := testManager(t, Codex())
	store := secrets.NewStore(m.Root)
	binding := state.BindingRecord{LogicalName: "oauth-codex", TargetHostPattern: "example.org", HeaderName: "X-Token", Scheme: "raw"}
	if err := store.Set(secrets.GlobalScope, binding.LogicalName, secrets.NewSecret("custom-value"), []state.BindingRecord{binding}); err != nil {
		t.Fatal(err)
	}
	if token, err := m.Load(); err != nil || token != nil {
		t.Error("user secret interpreted as Codex login")
	}
	check := func() {
		t.Helper()
		v, err := store.Get(secrets.GlobalScope, binding.LogicalName)
		if err != nil || v == nil || v.Reveal() != "custom-value" {
			t.Error("custom secret lost")
		}
		records, err := store.List(secrets.GlobalScope)
		if err != nil || len(records) != 1 || records[0] != binding {
			t.Error("custom bindings lost")
		}
	}
	dir := t.TempDir()
	writeCodexAuth(t, filepath.Join(dir, "auth.json"), time.Now().Add(time.Hour).Unix(), "private-refresh")
	if err := m.LinkNative(dir); err != nil {
		t.Fatal(err)
	}
	check()
	if err := m.Remove(); err != nil {
		t.Fatal(err)
	}
	check()
	tok, err := ReadCodexCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Save(*tok); err != nil {
		t.Fatal(err)
	}
	check()
	if err := m.Remove(); err != nil {
		t.Fatal(err)
	}
	check()
}
