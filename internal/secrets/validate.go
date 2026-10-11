// Store-input validation (§secrets): scopes map to directories and logical
// names to files under <stateRoot>/secrets — a hostile scope or logical name
// is a filesystem write/read primitive (path traversal, the reserved _global
// internal dir, Windows reserved device names). The scope rule MIRRORS
// cli.ResolveID (§host-layout: [A-Za-z0-9._-]+ single segment, "." / ".." and
// the reserved _global rejected).
package secrets

import (
	"fmt"
	"strings"

	"asb/internal/cli"
)

// logicalRE is the logical-name charset: a single path segment of letters/
// digits/dot/underscore/hyphen. The name is joined into
// <scopeDir>/<logical>.bin|.json — any separator inside it escapes the store.
// Leading underscores are allowed ONLY for the reserved internal names
// (ReservedLogical: __smb/__desktop, written by the mount flow).
const logicalCharset = "[A-Za-z0-9._-]"

// windowsReserved are device names that must never be used as file or
// directory names on Windows (case-insensitive; "nul.bin" still hits the
// device even with an extension).
var windowsReserved = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

// isWindowsReservedName reports whether name hits a reserved device when used
// as a file/dir name on Windows: the stem before the FIRST dot decides
// ("nul.txt" is the NUL device just like "nul").
func isWindowsReservedName(name string) bool {
	stem := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		stem = name[:i]
	}
	return windowsReserved[strings.ToLower(stem)]
}

// ValidateScope checks a secret scope: "global" (the public constant) or a
// valid sandbox id per cli.ResolveID's rules (§host-layout). Typed error.
func ValidateScope(scope string) error {
	if scope == GlobalScope {
		return nil
	}
	if scope == "" {
		return fmt.Errorf("secret scope required (a sandbox id or \"global\")")
	}
	if scope == cli.ReservedID {
		return fmt.Errorf("secret scope %q is reserved (the internal global-scope directory)", scope)
	}
	// Mirror cli.ResolveID: single segment [A-Za-z0-9._-]+, no "." / ".."
	// (both match the charset but resolve outside the store).
	if !cli.SandboxIDRE.MatchString(scope) {
		return fmt.Errorf("invalid secret scope %q: must be a sandbox id matching [A-Za-z0-9._-]+ or \"global\"", scope)
	}
	if scope == "." || scope == ".." {
		return fmt.Errorf("invalid secret scope %q: path traversal is not allowed", scope)
	}
	if isWindowsReservedName(scope) {
		return fmt.Errorf("invalid secret scope %q: Windows reserved device name", scope)
	}
	return nil
}

// ValidateLogicalName checks a logical secret name (it becomes the blob
// filename). Single segment of %s, no "." / "..", no Windows reserved device
// names. Typed error.
func ValidateLogicalName(logical string) error {
	if logical == "" {
		return fmt.Errorf("logical name required")
	}
	if !isLogicalCharset(logical) {
		return fmt.Errorf("invalid secret name %q: must match %s+ (letters, digits, dot, underscore, hyphen; no path separators)", logical, logicalCharset)
	}
	if logical == "." || logical == ".." {
		return fmt.Errorf("invalid secret name %q: path traversal is not allowed", logical)
	}
	if isWindowsReservedName(logical) {
		return fmt.Errorf("invalid secret name %q: Windows reserved device name", logical)
	}
	return nil
}

// isLogicalCharset reports whether every rune of s is in the logical-name
// charset (single segment; no separators).
func isLogicalCharset(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return len(s) > 0
}

// ValidateSecretValue rejects control characters (C0 U+0000–U+001F, DEL) in a
// stored value (§14 ingest): a piped value survives the CLI's trailing-only
// trim, and an embedded newline would start a NEW line in the rendered Squid
// include — a config injection that still PASSES `squid -k parse`, so
// validate-before-swap on the gateway cannot catch it.
func ValidateSecretValue(value string) error {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] == 0x7F {
			return fmt.Errorf(
				"secret value contains a control character (U+%04X): values ride inside a quoted Squid token — newlines/quotes there are a config-injection vector; pass the value without line breaks (piped stdin or prompt)",
				value[i])
		}
	}
	return nil
}
