package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"asb/internal/oauth"
	"asb/internal/state"
)

// A registration tracks providers that may need cleanup. True permits renewal.
// False marks a pending deployment until gateway and guest setup both succeed.
// A nil filter selects all providers during foreground configuration only.
type oauthProviders map[string]bool

func sandboxOAuthProviders(root string, st *state.State) oauthProviders {
	if st.Config.Tailnet != nil {
		return nil
	}
	return configuredOAuthProviders(root)
}

func configuredOAuthProviders(root string) oauthProviders {
	return oauthProviders(nil).configured(root)
}

func (allowed oauthProviders) configured(root string) oauthProviders {
	enabled := oauthProviders{}
	for _, p := range oauth.Providers() {
		active, tracked := allowed[p.Name]
		if allowed != nil && !tracked {
			continue
		}
		token, err := (oauth.Manager{Root: root, Provider: p}).Load()
		// An unavailable credential is still configured. Keep its guest settings
		// and exchange restrictions, but never reuse an old gateway bearer.
		if token != nil || err != nil {
			enabled[p.Name] = allowed == nil || active
		}
	}
	return enabled
}

func (providers oauthProviders) hasActive() bool {
	for _, active := range providers {
		if active {
			return true
		}
	}
	return false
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

// activationInclude runs under GatewayAdapter's deployment lock. Record new
// providers before returning any bearer to Squid. A failed deployment leaves
// a durable cleanup target and does not promote it to the worker's renewal set.
func (enabled oauthProviders) activationInclude(env *Env, st *state.State, injectGit bool) func() (string, error) {
	return func() (string, error) {
		if len(enabled) > 0 {
			registered, err := readOAuthTarget(env, st)
			if err != nil {
				return "", err
			}
			if registered == nil {
				registered = oauthProviders{}
			}
			changed := false
			for name := range enabled {
				if _, ok := registered[name]; !ok {
					registered[name] = false
					changed = true
				}
			}
			if changed {
				if err := registerOAuthSandbox(env, st, registered); err != nil {
					return "", err
				}
			}
		}
		return enabled.renderSecrets(env, st, injectGit)
	}
}
