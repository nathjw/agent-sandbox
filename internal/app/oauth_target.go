package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"asb/internal/oauth"
	"asb/internal/state"
)

// A nil filter allows all providers during foreground activation. Renewal
// uses the explicit set last activated on this VM, even after worker restarts.
type oauthProviders map[string]bool

func configuredOAuthProviders(root string) oauthProviders {
	return oauthProviders(nil).configured(root)
}

func (allowed oauthProviders) configured(root string) oauthProviders {
	enabled := oauthProviders{}
	for _, p := range oauth.Providers() {
		if allowed != nil && !allowed[p.Name] {
			continue
		}
		token, err := (oauth.Manager{Root: root, Provider: p}).Load()
		// An unavailable credential is still configured. Keep its guest settings
		// and exchange restrictions, but never reuse an old gateway bearer.
		if token != nil || err != nil {
			enabled[p.Name] = true
		}
	}
	return enabled
}

type oauthTarget struct {
	Gateway   string         `json:"gateway"`
	Providers oauthProviders `json:"providers"`
}

func oauthTargetPath(env *Env, st *state.State) string {
	return filepath.Join(env.StateRoot, "oauth", "targets", st.ID)
}

func readOAuthTarget(env *Env, st *state.State) (oauthProviders, error) {
	if st.VMS == nil {
		return nil, nil
	}
	raw, err := os.ReadFile(oauthTargetPath(env, st))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Legacy registrations contain just the gateway name and cover Claude only.
	if string(raw) == st.VMS.Gateway.Name {
		return oauthProviders{"claude": true}, nil
	}
	if len(raw) > 0 && raw[0] != '{' {
		return nil, nil
	}
	var target oauthTarget
	if json.Unmarshal(raw, &target) != nil || len(target.Providers) == 0 {
		return nil, fmt.Errorf("invalid OAuth registration for %s", st.ID)
	}
	if target.Gateway != st.VMS.Gateway.Name {
		return nil, nil
	}
	return target.Providers, nil
}

func oauthSandboxRegistered(env *Env, st *state.State) bool {
	registered, _ := readOAuthTarget(env, st)
	return len(registered) > 0
}

func registerOAuthSandbox(env *Env, st *state.State, providers oauthProviders) error {
	if st.VMS == nil {
		return nil
	}
	path := oauthTargetPath(env, st)
	if len(providers) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dir), ".target-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(oauthTarget{Gateway: st.VMS.Gateway.Name, Providers: providers})
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
