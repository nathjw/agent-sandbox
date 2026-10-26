package vmfactory

import (
	"strings"

	"asb/internal/artifacts"
)

// NestedPackagesToken marks where the nested-sandbox package block belongs in
// the sandbox template. It is expanded by the build (not by the artifact
// renderer) because the choice is a BUILD option, not a provider: a template
// built with --nested carries the KVM/libvirt userspace, and one built without
// it stays lean. Resolving it before the content hash makes --nested part of
// the template's identity — flipping the flag changes the hash, which is
// exactly the rebuild a different guest body requires.
const NestedPackagesToken = artifacts.NestedPackagesToken

// ExpandNestedTokenForRender is the exported form of expandNestedToken for
// non-build callers that need a renderable body (tplcheck). The build uses the
// unexported form so the token's resolution stays adjacent to the hash.
func ExpandNestedTokenForRender(body string, nested bool) string {
	return expandNestedToken(body, nested)
}

// ExpandBuildTokensForRender resolves BOTH build-option tokens (nested packages
// and the build-host egress proxy) for non-build callers that need a renderable
// body. The build resolves them itself so the order relative to the content
// hash stays explicit.
func ExpandBuildTokensForRender(body string, nested bool, buildProxy, buildProxyCA string) string {
	return resolveBuildProxyCleanup(resolveBuildProxyRuncmd(resolveBuildProxyCA(resolveBuildProxy(expandNestedToken(body, nested), buildProxy), buildProxyCA), buildProxy, buildProxyCA), buildProxy)
}

// expandNestedToken replaces the token with the nested package block (nested)
// or removes the line entirely (not nested). The token always sits on its own
// line: `packages:` is a block sequence, so a whole-line swap keeps the YAML
// valid, and removing the line leaves the surrounding list intact.
func expandNestedToken(body string, nested bool) string {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.Contains(line, NestedPackagesToken) {
			if nested {
				out = append(out, nestedPkgLines()...)
			}
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// nestedPkgLines is the nested package list, emitted as plain `packages:`
// entries. The build owns the list because the token lives in the template
// body; a test pins it against the artifact fragment so the two cannot drift.
func nestedPkgLines() []string {
	return []string{
		"  # --- nested-sandbox toolchain (--nested build) ---",
		"  # A nested sandbox runs asb itself, so it needs the KVM/libvirt",
		"  # userspace install.sh puts on a bare Ubuntu host. /dev/kvm itself",
		"  # comes from the HOST exposing virtualization extensions to this guest.",
		"  #",
		"  # qemu-system-x86, NOT qemu-kvm: qemu-kvm is a VIRTUAL package on noble",
		"  # (only a `Provides:` from qemu-system-x86), and cloud-init filters the",
		"  # package list against `apt-cache pkgnames` — an exact-NAME membership",
		"  # test. A virtual package therefore reads as \"unavailable\" and is never",
		"  # even attempted, which fails the WHOLE package module and aborts the",
		"  # template build. (install.sh can use qemu-kvm because apt resolves the",
		"  # Provides at install time; cloud-init's pre-check cannot.)",
		"  - qemu-system-x86",
		"  - libvirt-daemon-system",
		"  - virtinst",
		"  - qemu-utils",
		"  - bridge-utils",
		"  - dnsmasq-base",
	}
}

// BuildProxyToken marks where the build-host egress proxy block belongs.
// Resolved by the BUILD (like NestedPackagesToken) because it describes the
// BUILD HOST, not the guest: it must not enter the template's content hash as
// a provider choice, but it DOES change the rendered body, so it is resolved
// before the hash.
const BuildProxyToken = "{{ASB_BUILD_PROXY}}"

// resolveBuildProxy renders the cloud-init block that routes the TEMPLATE VM's
// traffic through the build host's egress proxy.
//
// Why this is needed: a template build creates a VM with only the management
// NIC and NO gateway — the create pipeline's per-sandbox proxy push happens
// long after. On a host whose own egress is a proxy (a nested sandbox), the
// template's apt/npm/curl calls dial origins directly and hit a blackhole, so
// cloud-init's package module fails ("Unable to fetch some archives") and the
// whole build aborts.
//
// proxyURL "" (a normal host with direct egress) renders NOTHING, keeping the
// template body — and its pinned hash — unchanged for those hosts.
func resolveBuildProxy(body, proxyURL string) string {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if !strings.Contains(line, BuildProxyToken) {
			out = append(out, line)
			continue
		}
		proxyURL = strings.TrimSpace(proxyURL)
		if proxyURL == "" {
			continue // normal host: the token disappears entirely
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		// The template's write_files entries are 2-space indented under
		// write_files:; the block reuses that indent.
		block := []string{
			indent + "# The BUILD HOST's egress proxy CA: that proxy MITMs TLS with its own",
			indent + "# its own yet, so cloud-init's apt/npm would dial origins directly —",
			indent + "# a blackhole on a proxy-only host (a nested build). The create",
			indent + "# pipeline overwrites apt.conf.d/95proxy per-sandbox, so a clone",
			indent + "# never inherits it.",
			indent + "- path: /etc/apt/apt.conf.d/95proxy",
			indent + "  permissions: \"0o644\"",
			indent + "  owner: root:root",
			indent + "  content: |",
			indent + "    Acquire::http::Proxy \"" + proxyURL + "\";",
			indent + "    Acquire::https::Proxy \"" + proxyURL + "\";",
			indent + "# BUILD-ONLY proxy file. It is NOT /etc/environment and NOT",
			indent + "# pam_env.conf: both of those would carry the BUILD HOST's proxy into",
			indent + "# every clone forever, and pam_env's DEFAULT= entries would then",
			indent + "# OVERRIDE the per-sandbox proxy the create pipeline pushes (observed",
			indent + "# live: a nested sandbox kept dialing its BUILD host's gateway,",
			indent + "# unreachable from inside, so every request timed out). This file is",
			indent + "# read ONLY during the template build, then deleted by runcmd below.",
			indent + "- path: /etc/asb/build-proxy",
			indent + "  permissions: \"0o644\"",
			indent + "  owner: root:root",
			indent + "  content: |",
			indent + "    BUILD_PROXY=" + proxyURL,
			indent + "# Also install a PROFILE script: the agents install as the `agent` user",
			indent + "# via `sudo -iu agent`, which starts a fresh LOGIN shell. That shell",
			indent + "# reads /etc/profile.d and therefore needs the proxy there — the",
			indent + "# runcmd exports do not survive `sudo -u`. Deleted with the file above",
			indent + "# at the end of the build, so no clone inherits it.",
			indent + "- path: /etc/profile.d/00-asb-build-proxy.sh",
			indent + "  permissions: \"0o644\"",
			indent + "  owner: root:root",
			indent + "  content: |",
			indent + "    export http_proxy=" + proxyURL,
			indent + "    export https_proxy=" + proxyURL,
			indent + "    export HTTP_PROXY=" + proxyURL,
			indent + "    export HTTPS_PROXY=" + proxyURL,
			indent + "    export no_proxy=localhost,127.0.0.1",
			indent + "    export NO_PROXY=localhost,127.0.0.1",
		}
		out = append(out, block...)
	}
	return strings.Join(out, "\n")
}

// BuildProxyCAToken marks where the build-host proxy's CA belongs. That proxy
// terminates TLS (ssl_bump) and re-mints each origin certificate from its own
// CA, so every curl/wget/apt call inside the TEMPLATE VM fails certificate
// verification unless the guest trusts it. The CA is INSTALLED but never
// trusted implicitly: only a proxied build carries it, and the create pipeline
// replaces the guest's trust material per-sandbox later.
const BuildProxyCAToken = "{{ASB_BUILD_PROXY_CA}}"

// resolveBuildProxyCA renders the CA install block (proxied builds) or removes
// the token line (direct-egress hosts, whose body must stay clean).
func resolveBuildProxyCA(body, caPEM string) string {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	caPEM = strings.TrimSpace(caPEM)
	for _, line := range lines {
		if !strings.Contains(line, BuildProxyCAToken) {
			out = append(out, line)
			continue
		}
		if caPEM == "" {
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		block := []string{
			indent + "# Egress-proxy CA of the BUILD host (nested build). That proxy",
			indent + "# terminates TLS and re-mints origin certs from this CA, so the",
			indent + "# template's curl/wget/apt fail verification without it. The create",
			indent + "# pipeline replaces trust material per-sandbox later.",
			indent + "- path: /usr/local/share/ca-certificates/asb-build-proxy-ca.crt",
			indent + "  permissions: \"0o644\"",
			indent + "  owner: root:root",
			indent + "  content: |",
		}
		for _, caLine := range strings.Split(caPEM, "\n") {
			block = append(block, indent+"    "+caLine)
		}
		out = append(out, block...)
	}
	return strings.Join(out, "\n")
}

// BuildProxyRuncmdToken marks a runcmd slot where the build-host proxy exports
// belong. cloud-init's runcmd runs each command with its OWN environment (it
// does not source /etc/environment or /etc/profile.d), so a `curl | bash`
// installer called there has no proxy and dials origins directly — a timeout
// on a proxy-only host. The exports must therefore be INLINE in the script.
//
// The token is its own array entry: cloud-init joins the list with newlines,
// so exporting on one entry covers every later entry in the same shell.
const BuildProxyRuncmdToken = "{{ASB_BUILD_PROXY_RUNCMD}}"

// BuildProxyCleanupToken marks the LAST runcmd slot: it deletes the build-only
// proxy file so the finished template carries no proxy into its clones. A
// clone's egress is its own per-sandbox gateway, pushed by the create pipeline
// — baking the BUILD host's proxy into the image would point every clone at an
// address that is unreachable from inside a sandbox (observed live as total
// egress timeout).
const BuildProxyCleanupToken = "{{ASB_BUILD_PROXY_CLEANUP}}"

// resolveBuildProxyCleanup replaces the trailing cleanup token with the file
// removal (proxied build) or drops the line (direct-egress host: no file was
// created, and a literal token would break the YAML).
func resolveBuildProxyCleanup(body, proxyURL string) string {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if !strings.Contains(line, BuildProxyCleanupToken) {
			out = append(out, line)
			continue
		}
		if strings.TrimSpace(proxyURL) == "" {
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		out = append(out, indent+"- 'rm -f /etc/asb/build-proxy /etc/profile.d/00-asb-build-proxy.sh'")
	}
	return strings.Join(out, "\n")
}

// resolveBuildProxyRuncmd replaces the runcmd token with the export line
// (proxied build) or removes it (direct-egress host, keeping the body clean).
func resolveBuildProxyRuncmd(body, proxyURL, caPEM string) string {
	proxyURL = strings.TrimSpace(proxyURL)
	hasBuildProxyCA := strings.TrimSpace(caPEM) != ""
	if proxyURL == "" {
		// Strip the token line (it is a standalone YAML sequence entry).
		lines := strings.Split(body, "\n")
		out := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.Contains(line, BuildProxyRuncmdToken) {
				continue
			}
			out = append(out, line)
		}
		return strings.Join(out, "\n")
	}
	// NODE_EXTRA_CA_CERTS is load-bearing for npm: Node ships its OWN CA
	// bundle and ignores the system store, so a TLS-terminating proxy makes
	// every registry call fail SELF_SIGNED_CERT_IN_CHAIN unless Node is told
	// where the CA is. The path is the one resolveBuildProxyCA writes.
	// Source the build-only file, export, then REMOVE it: the template must not
	// carry a proxy into its clones (a clone's proxy is the per-sandbox gateway,
	// pushed by create). Deleting it here means only runcmd's own shell — this
	// build — ever sees these values.
	exports := "set -a; . /etc/asb/build-proxy; set +a; " +
		"export http_proxy=\"$BUILD_PROXY\" https_proxy=\"$BUILD_PROXY\" " +
		"HTTP_PROXY=\"$BUILD_PROXY\" HTTPS_PROXY=\"$BUILD_PROXY\" " +
		"no_proxy=localhost,127.0.0.1 NO_PROXY=localhost,127.0.0.1"
	// A SECOND token (the LAST runcmd entry) removes the file, so every entry
	// between the two runs with the build proxy set and the finished template
	// carries none of it. Removing it in the FIRST entry would strip the proxy
	// from every later installer.
	// Node ignores the system trust store; point it at the CA this same render
	// installs (the file only exists on a proxied build).
	if hasBuildProxyCA {
		exports += " NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/asb-build-proxy-ca.crt"
		// Install the CA into the SYSTEM trust store before any vendor fetch.
		// The file rides write_files (which runs before packages), but relying
		// on the ca-certificates postinst to pick it up couples the build to
		// that package module succeeding — on Kali it does not always (a
		// distro-package failure aborts the module), and then every `curl` in
		// runcmd dies with "self-signed certificate in certificate chain".
		exports += "; update-ca-certificates >/dev/null 2>&1 || true"
	}
	// NOTE: single-quoted YAML scalar (the shell string contains `$` and no
	// single quotes), so the YAML stays valid; a double-quoted scalar would be
	// cut by the embedded quotes and produce a parse error at the runcmd block.
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.Contains(line, BuildProxyRuncmdToken) {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			out = append(out, indent+"- '"+exports+"'")
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
