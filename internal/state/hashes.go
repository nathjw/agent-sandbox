package state

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

// BindingRecord is the state-side snapshot of one secret binding
// (value never persisted here).
type BindingRecord struct {
	LogicalName       string `json:"logicalName"`
	HeaderName        string `json:"headerName"`
	TargetHostPattern string `json:"targetHostPattern"`
	TargetPort        int    `json:"targetPort,omitempty"`
	Scheme            string `json:"scheme"` // raw|bearer|token|basic
	BasicUsername     string `json:"basicUsername,omitempty"`
	// GitHubOwner scopes a GitHub token to one account or organization: the
	// top-level path segment of github.com/<owner>/* and
	// api.github.com/repos/<owner>/*. Empty = an unscoped/default binding.
	GitHubOwner string `json:"githubOwner,omitempty"`
}

// GitIdentity is the host git identity (name + email, preflight-checked).
type GitIdentity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// CAMaterialHash: sha256(certPem + "\n" + keyPem) — the warm-refresh gate.
func CAMaterialHash(certPem, keyPem string) string {
	sum := sha256.Sum256([]byte(certPem + "\n" + keyPem))
	return hex.EncodeToString(sum[:])
}

// GitIdentityHash: sha256(name + "\n" + email) — the canonical two-field form.
func GitIdentityHash(name, email string) string {
	sum := sha256.Sum256([]byte(name + "\n" + email))
	return hex.EncodeToString(sum[:])
}

// AllowlistHash: sha256(httpBody + "\x00" + dnsBody) — the warm-refresh
// gate: BOTH includes derive from the same merged entry set, so one hash gates the
// lockstep pair; the NUL separator keeps the two bodies unambiguous.
func AllowlistHash(httpBody, dnsBody string) string {
	sum := sha256.Sum256([]byte(httpBody + "\x00" + dnsBody))
	return hex.EncodeToString(sum[:])
}

// SecretCanonicalHash canonical form: sort bindings Ordinal by
// (LogicalName, TargetHostPattern, HeaderName); lines
// "Logical\tTarget\tHeader\tScheme\tBasicUser\tsha256(value)|<missing>\n";
// outer SHA-256 (uppercase hex). Value hash keeps secrets out of serialization.
func SecretCanonicalHash(bindings []BindingRecord, values map[string]string) string {
	sorted := make([]BindingRecord, len(bindings))
	copy(sorted, bindings)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.LogicalName != b.LogicalName {
			return a.LogicalName < b.LogicalName
		}
		if a.TargetHostPattern != b.TargetHostPattern {
			return a.TargetHostPattern < b.TargetHostPattern
		}
		return a.HeaderName < b.HeaderName
	})
	var sb strings.Builder
	for _, b := range sorted {
		vh := "<missing>"
		if v, ok := values[b.LogicalName]; ok {
			sum := sha256.Sum256([]byte(v))
			vh = hex.EncodeToString(sum[:])
		}
		sb.WriteString(b.LogicalName + "\t" + b.TargetHostPattern + "\t" + b.HeaderName +
			"\t" + b.Scheme + "\t" + b.BasicUsername + "\t" + vh + "\n")
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// AgentConfigHash: canonical hash of an agent config seed (the warm-refresh
// gate):
// sorted "name\tsha256(bytes)\n" lines per config file; outer sha256 hex.
// The EMPTY seed hashes the empty canonical form (never "") — a zero/absent
// stamp always differs from it, so an agent that ships no config files still
// seeds once (the push mkdirs the per-agent home and materializes any
// manifest-required file, e.g. claude's settings.json).
func AgentConfigHash(files map[string][]byte) string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var sb strings.Builder
	for _, n := range names {
		sum := sha256.Sum256(files[n])
		sb.WriteString(n + "\t" + hex.EncodeToString(sum[:]) + "\n")
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:])
}

// GlobalAgentsHash: canonical hash of a profile's CLI→agent global-config
// mapping (the warm-refresh gate):
// sorted "cli\tagent\tsha256(config seed)\n" lines; outer sha256 hex.
// configHashes is keyed by CLI; a missing entry hashes as an empty string,
// so an unresolved agent still changes the gate rather than silently
// matching a previous push.
func GlobalAgentsHash(mapping, configHashes map[string]string) string {
	names := make([]string, 0, len(mapping))
	for cli := range mapping {
		names = append(names, cli)
	}
	sort.Strings(names)
	var sb strings.Builder
	for _, cli := range names {
		sb.WriteString(cli + "\t" + mapping[cli] + "\t" + configHashes[cli] + "\n")
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:])
}

// Fingerprint8 is the fingerprint-only log form: sha256_8=<8hex>
// (secrets never logged; fingerprints only).
func Fingerprint8(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}
