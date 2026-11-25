// Package guest: the SSH/SFTP guest channel. In-process
// x/crypto/ssh + pkg/sftp for captured execs and transfers; the four
// invocation shapes as pure builders; POSIX single-quote; staged push/pull.
package guest

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
)

// Shape 1 — Root argv exec: session command argv
// [sudo, bash, -c, <body>, <name>, <args>…] — exec'd directly, no shell join;
// $0=<name> labels errors. Multi-statement root scripts with positional args.
func RootBashScriptInvocation(name, body string, args ...string) []string {
	argv := []string{"sudo", "bash", "-c", body, name}
	return append(argv, args...)
}

// Shape 2 — Agent argv exec: [sudo, -iu, agent, bash, -lc, <innerScript>];
// agent commands needing login env. innerScript may itself be the shape-3
// base64 wrapper.
func AgentExecArgs(innerScript string) []string {
	return []string{"sudo", "-iu", "agent", "bash", "-lc", innerScript}
}

// Shape 3 — Base64-shielded login-shell string: REQUIRED when a
// multi-statement body rides bash -lc (the outer login shell space-joins argv
// WITHOUT quoting and would expand $var at empty scope). Base64 token
// (A-Za-z0-9+/=) survives untouched; args POSIX-quoted.
func Base64Shielded(body string, args ...string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	cmd := fmt.Sprintf("echo %s | base64 -d | bash -s --", encoded)
	for _, a := range args {
		cmd += " " + POSIXSingleQuote(a)
	}
	return cmd
}

// Shape 4 — Python stdin form (available for future python helpers).
func PythonStdin(body string, args ...string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	cmd := fmt.Sprintf("echo %s | base64 -d | python3 -", encoded)
	for _, a := range args {
		cmd += " " + POSIXSingleQuote(a)
	}
	return cmd
}

// DirectAgentArgs is the direct-ssh-as-agent variant of shape 2 (no
// `sudo -iu agent` prefix — the in-process client connects as agent):
// argv [bash, -lc, <inner>]. The inner string rides RAW here; the SSH join
// layer (joinSSHCommand) owns the quoting so it is applied exactly once.
func DirectAgentArgs(inner string) []string {
	return []string{"bash", "-lc", inner}
}

// PlainAgentArgs runs file maintenance without sourcing login profiles.
// Application launches use DirectAgentArgs to load the guest environment.
func PlainAgentArgs(inner string) []string {
	return []string{"bash", "-c", inner}
}

// POSIXSingleQuote: ' + value with each embedded ' backslash-escaped
// (guest-shell strings; distinct from the PowerShell-boundary escaper).
func POSIXSingleQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

// ProxyAwarePrefix composes the proxy-aware exec wrapper env prefix:
// proxy at the gateway in BOTH env cases (curl honors `http_proxy` only in
// lowercase — uppercase HTTP_PROXY is ignored for http:// URLs, a CGI-security
// measure; other tools read one case or the other), fixed NO_PROXY both cases,
// CA path for Node.
func ProxyAwarePrefix(gatewayIP string) string {
	return fmt.Sprintf(
		"env http_proxy=http://%s:3128 https_proxy=http://%s:3128 HTTP_PROXY=http://%s:3128 HTTPS_PROXY=http://%s:3128 no_proxy=localhost,127.0.0.1 NO_PROXY=localhost,127.0.0.1 NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/asb-ca.crt",
		gatewayIP, gatewayIP, gatewayIP, gatewayIP)
}

// ProxyAwareAgentCommand wraps inner as a proxy-aware agent command:
// shape 2 argv with the env prefix composed in.
func ProxyAwareAgentCommand(gatewayIP, inner string) []string {
	return DirectAgentArgs(ProxyAwarePrefix(gatewayIP) + " " + inner)
}

// GuestCommandTimeoutError is the typed timeout (named VM + duration;
// never a raw cancel).
type GuestCommandTimeoutError struct {
	VM       string
	Duration string
}

func (e *GuestCommandTimeoutError) Error() string {
	return fmt.Sprintf("guest command on %s timed out after %s", e.VM, e.Duration)
}

// HashPayload is a stable content fingerprint for push dedup/logging
// (fingerprint-only logging).
func HashPayload(b []byte) string {
	sum := sha256.Sum256(b)
	return fmt.Sprintf("len=%d sha256_8=%x", len(b), sum[:8])
}

// joinSSHCommand renders argv for the ssh exec channel: the far side parses
// ONE string with the login shell, so elements with spaces/quotes must ride
// POSIX single-quotes (bare tokens pass through). Without this, shape-1's
// `bash -c <body> <name> <args…>` is re-split and the body's words become
// separate commands.
func joinSSHCommand(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = joinQuoteIfNeeded(a)
	}
	return strings.Join(parts, " ")
}

func joinQuoteIfNeeded(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-', r == '/', r == ':', r == '=', r == '@', r == '+', r == '%':
		default:
			return POSIXSingleQuote(s)
		}
	}
	return s
}
