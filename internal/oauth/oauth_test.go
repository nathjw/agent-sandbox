package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"asb/internal/secrets"
)

func testManager(t *testing.T, p Provider) Manager {
	t.Helper()
	root := t.TempDir()
	if _, err := secrets.EnsureAgeKey(root); err != nil {
		t.Fatal(err)
	}
	return Manager{Root: root, Provider: p}
}

func testToken() Token {
	return Token{AccessToken: "access-secret", RefreshToken: "refresh-secret", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Scopes: Claude().Scopes, AccountUUID: "account", OrganizationUUID: "org"}
}

func TestPKCEAndLoginState(t *testing.T) {
	p := Claude()
	var authorize url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		sum := sha256.Sum256([]byte(payload["code_verifier"]))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != authorize.Get("code_challenge") || payload["state"] != authorize.Get("state") || payload["code"] != "code-secret" || payload["grant_type"] != "authorization_code" {
			t.Errorf("invalid exchange parameters")
		}
		fmt.Fprintf(w, `{"access_token":"access-secret","refresh_token":"refresh-secret","expires_in":3600,"scope":%q}`, strings.Join(p.Scopes, " "))
	}))
	defer server.Close()
	p.TokenURL = server.URL
	m := testManager(t, p)
	err := m.Login(context.Background(), nil, func(u string) error {
		a, err := url.Parse(u)
		if err != nil {
			return err
		}
		authorize = a.Query()
		if authorize.Get("state") == "" || authorize.Get("code_challenge_method") != "S256" {
			t.Fatal("missing PKCE/state")
		}
		callback := authorize.Get("redirect_uri")
		bad, err := http.Get(callback + "?code=code-secret&state=wrong")
		if err != nil {
			return err
		}
		bad.Body.Close()
		if bad.StatusCode != http.StatusBadRequest {
			t.Fatal("invalid state accepted")
		}
		good, err := http.Get(callback + "?code=code-secret&state=" + authorize.Get("state"))
		if err != nil {
			return err
		}
		defer good.Body.Close()
		body, _ := io.ReadAll(good.Body)
		if strings.Contains(string(body), "code-secret") {
			t.Fatal("code exposed in callback response")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := m.Load()
	if err != nil || tok.AccessToken != "access-secret" {
		t.Fatalf("saved login: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(m.Root, "secrets", "_global", "oauth-claude.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "access-secret") || strings.Contains(string(raw), "refresh-secret") {
		t.Fatal("plaintext credential persisted")
	}
}

func TestConcurrentRefreshPersistsRotation(t *testing.T) {
	var calls atomic.Int32
	p := Claude()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var payload map[string]string
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if payload["refresh_token"] != "refresh-secret" || payload["grant_type"] != "refresh_token" || payload["scope"] != strings.Join(p.Scopes, " ") {
			t.Error("incorrect refresh")
		}
		fmt.Fprint(w, `{"access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":3600}`)
	}))
	defer server.Close()
	p.TokenURL = server.URL
	m := testManager(t, p)
	tok := testToken()
	tok.ExpiresAt = time.Now().Add(-time.Minute).UnixMilli()
	if err := m.Save(tok); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			next, err := m.Access(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			if next.RefreshToken != "rotated-refresh" {
				t.Error("stale refresh token")
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("refresh requests=%d, want 1", calls.Load())
	}
	next, err := m.Load()
	if err != nil || next.AccessToken != "rotated-access" {
		t.Fatalf("rotated credential not persisted: %v", err)
	}
}

func TestRefreshFailuresRetainCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		reauth bool
	}{
		{"revoked", 400, `{"error":"invalid_grant","error_description":"refresh-secret"}`, true},
		{"rate limit", 429, `{"error":"rate_limited"}`, false},
		{"outage", 503, `access-secret refresh-secret`, false},
		{"malformed", 200, `{"access_token":"access-secret"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
			defer server.Close()
			p := Claude()
			p.TokenURL = server.URL
			m := testManager(t, p)
			tok := testToken()
			tok.ExpiresAt = 1
			if err := m.Save(tok); err != nil {
				t.Fatal(err)
			}
			_, err := m.Access(context.Background())
			if err == nil || errors.Is(err, ErrReauthRequired) != tc.reauth {
				t.Fatalf("unexpected error: %v", err)
			}
			if strings.Contains(err.Error(), "refresh-secret") || strings.Contains(err.Error(), "access-secret") {
				t.Fatal("credentials leaked in error")
			}
			saved, err := m.Load()
			if err != nil || saved.RefreshToken != tok.RefreshToken {
				t.Fatal("failed refresh discards credential")
			}
		})
	}
}

func TestRefreshDoesNotFollowRedirect(t *testing.T) {
	var leaked atomic.Bool
	sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Store(true) }))
	defer sink.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	p := Claude()
	p.TokenURL = redirect.URL
	if _, err := p.Refresh(context.Background(), testToken()); err == nil {
		t.Fatal("redirect accepted")
	}
	if leaked.Load() {
		t.Fatal("refresh token forwarded to redirect")
	}
}

func TestSandboxLoginContainsNoCredentials(t *testing.T) {
	tok := testToken()
	body, err := SandboxCredentials(tok)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{tok.AccessToken, tok.RefreshToken} {
		if strings.Contains(string(body), secret) {
			t.Fatal("real token reaches sandbox")
		}
	}
	var data struct {
		Token Token `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		t.Fatal(err)
	}
	if !data.Token.ValidFor(24*time.Hour) || !strings.Contains(string(body), "user:mcp_servers") {
		t.Fatal("placeholder does not represent full login")
	}
}

func TestNativeSourceUsesLatestCredential(t *testing.T) {
	m := testManager(t, Claude())
	dir := t.TempDir()
	tok := testToken()
	write := func() {
		body, _ := json.Marshal(map[string]Token{"claudeAiOauth": tok})
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if err := m.LinkClaude(dir); err != nil {
		t.Fatal(err)
	}
	tok.AccessToken = "native-rotated-access"
	tok.RefreshToken = "native-rotated-refresh"
	write()
	next, err := m.Access(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if next.AccessToken != tok.AccessToken || next.RefreshToken != tok.RefreshToken {
		t.Fatal("native source is copied rather than shared")
	}
	if err := m.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadClaudeCredentials(dir); err != nil {
		t.Fatal("logout removes native host credential")
	}
}

func TestEarlyAccessRevocationRefreshesBeforeSession(t *testing.T) {
	p := Claude()
	var refreshed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			refreshed.Add(1)
			fmt.Fprint(w, `{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer new-access" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	p.TokenURL = server.URL
	p.ProfileURL = server.URL
	m := testManager(t, p)
	if err := m.Save(testToken()); err != nil {
		t.Fatal(err)
	}
	tok, err := m.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "new-access" || refreshed.Load() != 1 {
		t.Fatal("revoked but unexpired access token is not refreshed")
	}
}

func TestNativeRenewalDelegatesWithoutRedeemingRefreshToken(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("host shell fixture runs on Unix")
	}
	m := testManager(t, Claude())
	dir := t.TempDir()
	initial := testToken()
	initial.ExpiresAt = 1
	next := testToken()
	next.AccessToken = "native-new-access"
	next.RefreshToken = "native-new-refresh"
	for name, tok := range map[string]Token{".credentials.json": initial, "refreshed.json": next} {
		body, _ := json.Marshal(map[string]Token{"claudeAiOauth": tok})
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
test "$1 $2" = 'mcp list' || exit 7
test -z "${CLAUDE_CODE_OAUTH_TOKEN+x}" || exit 8
cp "$CLAUDE_CONFIG_DIR/refreshed.json" "$CLAUDE_CONFIG_DIR/.credentials.json"
`
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "unrelated-session-token")
	if err := m.LinkClaude(dir); err != nil {
		t.Fatal(err)
	}
	tok, err := m.Access(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tok.RefreshToken != next.RefreshToken {
		t.Fatal("native rotation is not read back from its credential source")
	}
}

func TestNativeRenewalClassifiesRevocationWithoutLeakingDiagnostics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("host shell fixture runs on Unix")
	}
	for _, tc := range []struct {
		name, output string
		reauth       bool
	}{{"revoked", `invalid_grant refresh-secret`, true}, {"network", "ETIMEDOUT refresh-secret", false}} {
		t.Run(tc.name, func(t *testing.T) {
			m := testManager(t, Claude())
			dir := t.TempDir()
			token := testToken()
			token.ExpiresAt = 1
			body, _ := json.Marshal(map[string]Token{"claudeAiOauth": token})
			if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), body, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\necho '"+tc.output+"' >&2\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			if err := m.LinkClaude(dir); err != nil {
				t.Fatal(err)
			}
			_, err := m.Access(context.Background())
			if err == nil || errors.Is(err, ErrReauthRequired) != tc.reauth {
				t.Fatalf("classification: %v", err)
			}
			if strings.Contains(err.Error(), "refresh-secret") {
				t.Fatal("native diagnostics leak credentials")
			}
		})
	}
}
