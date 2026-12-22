package oauth

import (
	"bytes"
	"context"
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

type nativeSource struct {
	Directory string `json:"directory"`
}

func (m Manager) sourcePath() string {
	return filepath.Join(m.Root, "oauth", m.Provider.Name+"-source.json")
}

func (m Manager) nativeDirectory() (string, error) {
	body, err := os.ReadFile(m.sourcePath())
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var source nativeSource
	if json.Unmarshal(body, &source) != nil || !filepath.IsAbs(source.Directory) {
		return "", fmt.Errorf("%s OAuth credential source is invalid", m.Provider.Name)
	}
	return source.Directory, nil
}

// NeedsRenewalCLI reports whether a configured login relies on the native
// CLI for refresh. Dedicated Claude logins refresh directly over HTTP.
func (m Manager) NeedsRenewalCLI() bool {
	if m.Provider.Name == "codex" {
		t, err := m.Load()
		return t != nil || errors.Is(err, ErrReauthRequired)
	}
	dir, _ := m.nativeDirectory()
	return dir != ""
}

func ReadClaudeCredentials(dir string) (*Token, error) {
	body, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if os.IsNotExist(err) {
		return nil, ErrReauthRequired
	}
	if err != nil {
		return nil, err
	}
	var data struct {
		Token *Token `json:"claudeAiOauth"`
	}
	if json.Unmarshal(body, &data) != nil {
		return nil, fmt.Errorf("Claude Code credential file is invalid")
	}
	if data.Token == nil || data.Token.AccessToken == "" || data.Token.RefreshToken == "" {
		return nil, ErrReauthRequired
	}
	return data.Token, nil
}

func (m Manager) readNative(dir string) (*Token, error) {
	switch m.Provider.Name {
	case "codex":
		return ReadCodexCredentials(dir)
	case "claude":
		return ReadClaudeCredentials(dir)
	default:
		return nil, fmt.Errorf("local login import unavailable for %q", m.Provider.Name)
	}
}

// LinkNative leaves rotation to the host CLI, using the latest login on disk.
func (m Manager) LinkNative(dir string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	t, err := m.readNative(dir)
	if err != nil {
		return err
	}
	release, err := m.lock()
	if err != nil {
		return err
	}
	defer release()
	body, _ := json.Marshal(nativeSource{Directory: dir})
	if err := os.WriteFile(m.sourcePath()+".tmp", body, 0o600); err != nil {
		return err
	}
	if err := os.Rename(m.sourcePath()+".tmp", m.sourcePath()); err != nil {
		return err
	}
	if m.Provider.Name == "codex" {
		return nil
	}
	return m.save(*t)
}

func runNativeClaude(ctx context.Context, dir string, login bool) error {
	args := []string{"mcp", "list"}
	if login {
		args = []string{"auth", "login", "--claudeai"}
	} else {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "claude", args...)
	if !login {
		hostexec.HideWindow(cmd)
	}
	if login {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	cmd.Dir = dir
	for _, e := range os.Environ() {
		key, _, _ := strings.Cut(e, "=")
		switch strings.ToUpper(key) {
		case "CLAUDE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "CLAUDECODE":
			continue
		}
		cmd.Env = append(cmd.Env, e)
	}
	cmd.Env = append(cmd.Env, "CLAUDE_CONFIG_DIR="+dir)
	if login {
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	var diagnostics limitedDiagnostics
	if !login {
		cmd.Stdout = &diagnostics
		cmd.Stderr = &diagnostics
	}
	err := cmd.Run()
	if !login {
		message := strings.ToLower(diagnostics.String())
		for _, marker := range []string{"invalid_grant", "oauth token has expired", "not logged in", "please run /login"} {
			if strings.Contains(message, marker) {
				return ErrReauthRequired
			}
		}
		if _, readErr := ReadClaudeCredentials(dir); errors.Is(readErr, ErrReauthRequired) {
			return ErrReauthRequired
		}
	}
	if err != nil {
		return fmt.Errorf("Claude Code could not %s the local login", map[bool]string{true: "authorize", false: "renew"}[login])
	}
	return nil
}

// limitedDiagnostics classifies native failures without exposing captured output.
type limitedDiagnostics struct{ bytes.Buffer }

func (d *limitedDiagnostics) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (1 << 20) - d.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = d.Buffer.Write(p)
	}
	return n, nil
}
