package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"asb/internal/secrets"
	"asb/internal/state"
)

type Manager struct {
	Root     string
	Provider Provider
}

func (m Manager) lock() (func(), error) {
	return state.AcquireFileLock(filepath.Join(m.Root, "oauth", m.Provider.Name+".lock"))
}

func (m Manager) credentialStore() *secrets.Store {
	// Keep existing Claude sessions readable at their original location.
	if m.Provider.Name == "claude" {
		return secrets.NewStore(m.Root)
	}
	return secrets.NewOAuthStore(m.Root)
}

func (m Manager) Load() (*Token, error) {
	if dir, err := m.nativeDirectory(); err != nil {
		return nil, err
	} else if dir != "" {
		return m.readNative(dir)
	}
	v, err := m.credentialStore().Get(secrets.GlobalScope, "oauth-"+m.Provider.Name)
	if err != nil || v == nil {
		return nil, err
	}
	var t Token
	if json.Unmarshal([]byte(v.Reveal()), &t) != nil {
		return nil, fmt.Errorf("%s OAuth credential is invalid", m.Provider.Name)
	}
	return &t, nil
}

func (m Manager) save(t Token) error {
	if t.AccessToken == "" || t.RefreshToken == "" {
		return fmt.Errorf("%s OAuth login requires access and refresh tokens", m.Provider.Name)
	}
	for _, scope := range m.Provider.Scopes {
		found := false
		for _, s := range t.Scopes {
			if s == scope {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%s OAuth login lacks scope %q; authorize a full login", m.Provider.Name, scope)
		}
	}
	body, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return m.credentialStore().Set(secrets.GlobalScope, "oauth-"+m.Provider.Name, secrets.NewSecret(string(body)), nil)
}

func (m Manager) Save(t Token) error {
	release, err := m.lock()
	if err != nil {
		return err
	}
	defer release()
	return m.save(t)
}

func (m Manager) Remove() error {
	release, err := m.lock()
	if err != nil {
		return err
	}
	defer release()
	if err := m.credentialStore().Remove(secrets.GlobalScope, "oauth-"+m.Provider.Name); err != nil {
		return err
	}
	if err := os.Remove(m.sourcePath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Access serializes refresh across CLI and background processes and reloads
// after taking the lock. Rotated credentials persist before distribution.
func (m Manager) Access(ctx context.Context) (*Token, error) {
	return m.access(ctx, "")
}

func (m Manager) access(ctx context.Context, rejected string) (*Token, error) {
	release, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer release()
	t, err := m.Load()
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, ErrReauthRequired
	}
	if t.ValidFor(RefreshMargin) && (rejected == "" || t.AccessToken != rejected) {
		return t, nil
	}
	if dir, err := m.nativeDirectory(); err != nil {
		return nil, err
	} else if m.Provider.Name == "codex" {
		return m.runCodex(ctx, dir, t)
	} else if dir != "" {
		if err := runNativeClaude(ctx, dir, false); err != nil {
			return nil, err
		}
		next, err := ReadClaudeCredentials(dir)
		if err != nil {
			return nil, err
		}
		if !next.ValidFor(0) {
			return nil, ErrReauthRequired
		}
		if err := m.save(*next); err != nil {
			return nil, err
		}
		return next, nil
	}
	next, err := m.Provider.Refresh(ctx, *t)
	if err != nil {
		return nil, err
	}
	if err := m.save(next); err != nil {
		return nil, err
	}
	return &next, nil
}

// Check verifies the access token before a host command starts a session.
// An early revocation refreshes once, then requests browser authorization.
func (m Manager) Check(ctx context.Context) (*Token, error) {
	t, err := m.Access(ctx)
	if err != nil {
		return nil, err
	}
	if m.Provider.ProfileURL == "" {
		return t, nil
	}
	check := func(t *Token) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.Provider.ProfileURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+t.AccessToken)
		if m.Provider.Name == "codex" {
			req.Header.Set("ChatGPT-Account-Id", t.AccountUUID)
		} else {
			req.Header.Set("anthropic-beta", "oauth-2025-04-20")
		}
		res, err := httpClient().Do(req)
		if err != nil {
			return fmt.Errorf("%s OAuth login verification is unavailable", m.Provider.Name)
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusUnauthorized {
			return ErrReauthRequired
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return fmt.Errorf("%s OAuth login verification returns HTTP %d", m.Provider.Name, res.StatusCode)
		}
		return nil
	}
	if err := check(t); err == nil {
		return t, nil
	} else if !errors.Is(err, ErrReauthRequired) {
		return nil, err
	}
	t, err = m.access(ctx, t.AccessToken)
	if err != nil {
		return nil, err
	}
	if err := check(t); err != nil {
		return nil, err
	}
	return t, nil
}

// SandboxCredentials describes a full login using public placeholders. Its
// expiry keeps the client from attempting refresh; the host owns renewal.
func SandboxCredentials(t Token) ([]byte, error) {
	t.CodexAuth = nil
	t.AccessToken = "asb-claude-oauth-access-placeholder"
	t.RefreshToken = "asb-claude-oauth-refresh-placeholder"
	t.ExpiresAt = 4102444800000
	t.RefreshTokenExpiresAt = 4102444800000
	return json.Marshal(map[string]Token{"claudeAiOauth": t})
}
