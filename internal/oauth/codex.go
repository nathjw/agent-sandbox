package oauth

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/hostexec"
)

func Codex() Provider {
	return Provider{Name: "codex", DisplayName: "Codex", Hosts: []string{"chatgpt.com"}, ProfileURL: "https://chatgpt.com/backend-api/wham/usage"}
}

// ReadCodexCredentials reads file-backed ChatGPT logins. The JWT expiry
// schedules renewal only. The provider checks the bearer in Manager.Check.
func ReadCodexCredentials(dir string) (*Token, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if os.IsNotExist(err) {
		return nil, ErrReauthRequired
	}
	if err != nil {
		return nil, err
	}
	var data struct {
		Mode   string `json:"auth_mode"`
		Tokens struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
			Account string `json:"account_id"`
		} `json:"tokens"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return nil, errors.New("invalid Codex auth.json")
	}
	t := data.Tokens
	if (data.Mode != "" && data.Mode != "chatgpt") || t.Access == "" || t.Refresh == "" || t.Account == "" {
		return nil, ErrReauthRequired
	}
	parts := strings.Split(t.Access, ".")
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" || strings.ContainsAny(t.Access+t.Account, "\r\n\x00") {
		return nil, errors.New("invalid Codex access token or account")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Exp  int64 `json:"exp"`
		Auth struct {
			Plan string `json:"chatgpt_plan_type"`
		} `json:"https://api.openai.com/auth"`
	}
	if err != nil || json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 {
		return nil, errors.New("missing or invalid Codex access token expiry")
	}
	return &Token{AccessToken: t.Access, RefreshToken: t.Refresh, AccountUUID: t.Account, ExpiresAt: claims.Exp * 1000, SubscriptionType: claims.Auth.Plan, CodexAuth: raw}, nil
}

// Codex owns both browser login and rotation. Dedicated sessions use a
// private temporary CODEX_HOME and keep the complete native file encrypted
// between invocations, including any provider-specific rotation metadata.
func (m Manager) runCodex(ctx context.Context, dir string, old *Token) (*Token, error) {
	linked := dir != ""
	if !linked {
		tmp, err := os.MkdirTemp(filepath.Join(m.Root, "oauth"), "codex-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		dir = tmp
		if old != nil {
			if err := os.WriteFile(filepath.Join(dir, "auth.json"), old.CodexAuth, 0600); err != nil {
				return nil, err
			}
		}
	} else if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	login := old == nil
	action := "login"
	timeout := 5 * time.Minute
	if !login {
		action = "app-server"
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", action, "-c", `cli_auth_credentials_store="file"`)
	cmd.Dir = dir
	for _, e := range os.Environ() {
		key, _, _ := strings.Cut(e, "=")
		switch strings.ToUpper(key) {
		case "CODEX_HOME", "CODEX_API_KEY", "OPENAI_API_KEY", "CODEX_ACCESS_TOKEN", "OPENAI_BASE_URL", "CODEX_REFRESH_TOKEN_URL_OVERRIDE", "CODEX_AUTH_TOKEN":
			continue
		}
		cmd.Env = append(cmd.Env, e)
	}
	cmd.Env = append(cmd.Env, "CODEX_HOME="+dir)
	var renewalErr error
	if login {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("Codex login failed: %w", err)
		}
	} else {
		// Codex can persist rotation before a subsequent account lookup
		// fails. Always read back the file before discarding a temporary home.
		renewalErr = refreshCodex(cmd)
	}
	t, err := ReadCodexCredentials(dir)
	if err != nil {
		return nil, err
	}

	if !linked && (old == nil || t.RefreshToken != old.RefreshToken || t.AccessToken != old.AccessToken) {
		if err := m.save(*t); err != nil {
			return nil, err
		}
	}
	if old != nil && (t.AccessToken == old.AccessToken || !t.ValidFor(0)) {
		if renewalErr != nil {
			return nil, renewalErr
		}
		return nil, errors.New("Codex did not renew the login; retry or run asb auth login codex --force")
	}
	return t, nil
}

// account/read asks the native client to rotate without making a model
// request. Discard all diagnostics and account details.
func refreshCodex(cmd *exec.Cmd) error {
	hostexec.HideWindow(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Codex for renewal: %w", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 1<<20)
	failure := errors.New("Codex login renewal failed; credentials are retained")
	for i, request := range []string{
		`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"asb","title":"asb","version":"1"}}}`,
		`{"method":"initialized"}
{"id":2,"method":"account/read","params":{"refreshToken":true}}`,
	} {
		if _, err := fmt.Fprintln(in, request); err != nil {
			return failure
		}
		for {
			if !lines.Scan() {
				return failure
			}
			var msg struct {
				ID     int             `json:"id"`
				Error  json.RawMessage `json:"error"`
				Result struct {
					Account *struct {
						Type string `json:"type"`
					} `json:"account"`
				} `json:"result"`
			}
			if json.Unmarshal(lines.Bytes(), &msg) != nil || msg.ID != i+1 {
				continue
			}
			if msg.Error != nil {
				if strings.Contains(string(msg.Error), "refresh_token_") || strings.Contains(string(msg.Error), "invalid_grant") {
					return ErrReauthRequired
				}
				return failure
			}
			if i == 1 && (msg.Result.Account == nil || msg.Result.Account.Type != "chatgpt") {
				return ErrReauthRequired
			}
			break
		}
	}
	return nil
}

// CodexSandboxCredentials builds a synthetic login from public metadata only.
// A future last_refresh and expiry keep the client from rotating placeholders.
func CodexSandboxCredentials(t Token) ([]byte, error) {
	claims, _ := json.Marshal(map[string]any{
		"exp": 4102444800, "email": "agent@asb.invalid",
		"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": t.AccountUUID, "chatgpt_plan_type": t.SubscriptionType},
	})
	jwt := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(claims) + ".YXNi"
	return json.Marshal(map[string]any{
		"auth_mode": "chatgpt", "last_refresh": "2099-01-01T00:00:00Z",
		"tokens": map[string]string{"id_token": jwt, "access_token": jwt, "refresh_token": "asb-codex-oauth-refresh-placeholder", "account_id": t.AccountUUID},
	})
}
