package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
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

// LinkClaude shares the native credential source. Claude Code remains the
// refresh owner and uses its own cross-process locks for rotation.
func (m Manager) LinkClaude(dir string) error {
	if m.Provider.Name != "claude" {
		return fmt.Errorf("local login import is available for Claude Code")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	t, err := ReadClaudeCredentials(dir)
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
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Claude Code could not %s the local login", map[bool]string{true: "authorize", false: "renew"}[login])
	}
	return nil
}
