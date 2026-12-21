// Package secrets: the host credential store —
// ~/.asb/secrets/<scope>/<logical>.bin (encrypted at rest: DPAPI on Windows,
// age keyfile on Linux), binding sidecars, presets, merge + profile
// filter, canonical hash.
package secrets

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"asb/internal/state"
)

// Reserved scopes/names: `_global` scope token is `global`.
const (
	GlobalScope    = "global"
	globalScopeDir = "_global"
)

// ReservedLogical names.
var ReservedLogical = map[string]bool{"__smb": true, "__desktop": true}

// Secret wraps a plaintext value with one-time Reveal (never logged/listed).
type Secret struct {
	value    string
	revealed bool
}

// NewSecret wraps a value.
func NewSecret(v string) *Secret { return &Secret{value: v} }

// Reveal exposes the value (one-time use sites: MPR mount, include render).
func (s *Secret) Reveal() string {
	s.revealed = true
	return s.value
}

// Fingerprint is the log-safe form: len=<n> sha256_8=<8hex>.
func (s *Secret) Fingerprint() string {
	return fmt.Sprintf("len=%d sha256_8=%s", len(s.value), fingerprint8(s.value))
}

func fingerprint8(v string) string {
	// small local sha256-8 helper (bytes via encoding: reuse state's is overkill)
	sum := sha256Sum([]byte(v))
	return hex8(sum)
}

// Store is the host credential store rooted at <stateRoot>/secrets. The
// at-rest mechanism is per-GOOS (tagged files): DPAPI on Windows, the age
// keyfile on Linux, a loud stub elsewhere.
type Store struct {
	root    string
	keyPath string
}

// NewStore returns the store. keyPath is the age identity keyfile —
// unused by the DPAPI path, required by the Linux one.
func NewStore(stateRoot string) *Store {
	return &Store{root: filepath.Join(stateRoot, "secrets"), keyPath: AgeKeyPath(stateRoot)}
}

// NewOAuthStore keeps encrypted sessions outside the user binding tree,
// using the same host encryption key and atomic writes.
func NewOAuthStore(stateRoot string) *Store {
	return &Store{root: filepath.Join(stateRoot, "oauth", "credentials"), keyPath: AgeKeyPath(stateRoot)}
}

// scopeDir maps the CLI scope token to the directory (global → _global).
func scopeDir(root, scope string) string {
	if scope == GlobalScope {
		return filepath.Join(root, globalScopeDir)
	}
	return filepath.Join(root, scope)
}

func (s *Store) valuePath(scope, logical string) string {
	return filepath.Join(scopeDir(s.root, scope), logical+".bin")
}

func (s *Store) metaPath(scope, logical string) string {
	return filepath.Join(scopeDir(s.root, scope), logical+".json")
}

// Set writes the encrypted value + binding metadata sidecar
// (`secret remove` deletes BOTH files). Scope + logical name are
// validated FIRST — they become directory/file names under the store, and a
// hostile one is a filesystem-write primitive (path traversal, the reserved
// _global dir, Windows device names). The value is rejected when it carries
// control characters (ingest rule: a newline in the rendered include is a
// config-injection vector that passes `squid -k parse`).
func (s *Store) Set(scope, logical string, value *Secret, bindings []state.BindingRecord) error {
	if err := ValidateScope(scope); err != nil {
		return err
	}
	if err := ValidateLogicalName(logical); err != nil {
		return err
	}
	if scope != GlobalScope && scope != "" {
		// sandbox ids validated at the CLI layer; _global is the reserved dir
		if logical == GlobalScope {
			return fmt.Errorf("logical name %q is reserved", GlobalScope)
		}
	}
	plain := value.Reveal()
	if err := ValidateSecretValue(plain); err != nil {
		return err
	}
	dir := scopeDir(s.root, scope)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	enc, err := protect(s.keyPath, []byte(plain))
	if err != nil {
		return fmt.Errorf("%s protect: %w", cryptoName, err)
	}
	if err := writeFileAtomic(s.valuePath(scope, logical), enc, 0o600); err != nil {
		return err
	}
	meta, err := jsonMarshalIndent(bindings)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.metaPath(scope, logical), meta, 0o600)
}

// Get loads + decrypts the value. Scope + logical validated (the path is a
// READ primitive — fail closed).
func (s *Store) Get(scope, logical string) (*Secret, error) {
	if err := ValidateScope(scope); err != nil {
		return nil, err
	}
	if err := ValidateLogicalName(logical); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(s.valuePath(scope, logical))
	if os.IsNotExist(err) {
		return nil, nil // missing = absent (renderers skip)
	}
	if err != nil {
		return nil, err
	}
	plain, err := unprotect(s.keyPath, raw)
	if err != nil {
		return nil, fmt.Errorf("%s unprotect %s/%s: %w", cryptoName, scope, logical, err)
	}
	return NewSecret(string(plain)), nil
}

// List returns the logical names + binding metadata in a scope (NEVER
// values). The scope is validated — it names the directory ReadDir
// walks.
func (s *Store) List(scope string) ([]state.BindingRecord, error) {
	if err := ValidateScope(scope); err != nil {
		return nil, err
	}
	dir := scopeDir(s.root, scope)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		// A dangling link also returns ENOENT and must fail the push.
		if _, statErr := os.Lstat(dir); os.IsNotExist(statErr) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	var out []state.BindingRecord
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		logical := strings.TrimSuffix(e.Name(), ".json")
		raw, err := os.ReadFile(s.metaPath(scope, logical))
		if err != nil {
			return nil, err
		}
		var bindings []state.BindingRecord
		if jsonUnmarshal(raw, &bindings) != nil {
			return nil, fmt.Errorf("invalid binding metadata for %s/%s", scope, logical)
		}
		out = append(out, bindings...)
	}
	sortBindings(out)
	return out, nil
}

// Remove deletes the value file + sidecar (both). Scope + logical
// validated — os.Remove on an unvalidated name is a delete primitive.
func (s *Store) Remove(scope, logical string) error {
	if err := ValidateScope(scope); err != nil {
		return err
	}
	if err := ValidateLogicalName(logical); err != nil {
		return err
	}
	for _, p := range []string{s.valuePath(scope, logical), s.metaPath(scope, logical)} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// sortBindings orders by (LogicalName, TargetHostPattern, HeaderName) — the
// canonical form's ordering (the warm-refresh hash input).
func sortBindings(b []state.BindingRecord) {
	sort.Slice(b, func(i, j int) bool {
		x, y := b[i], b[j]
		if x.LogicalName != y.LogicalName {
			return x.LogicalName < y.LogicalName
		}
		if x.TargetHostPattern != y.TargetHostPattern {
			return x.TargetHostPattern < y.TargetHostPattern
		}
		return x.HeaderName < y.HeaderName
	})
}

// jsonMarshalIndent / jsonUnmarshal / sha256Sum / hex8 keep imports local.

func jsonMarshalIndent(v interface{}) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, 0x0A), nil
}

func jsonUnmarshal(raw []byte, v interface{}) error {
	return json.Unmarshal(raw, v)
}

func sha256Sum(b []byte) [32]byte { return sha256.Sum256(b) }

func hex8(sum [32]byte) string { return hex.EncodeToString(sum[:8]) }
