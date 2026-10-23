package app

import (
	"net/url"
	"os"
	"strconv"
	"strings"
)

// NestedEgress describes how a sandbox reaches origins when the host running
// `asb` is ITSELF a sandbox.
//
// The chain is: inner sandbox → inner gateway (its own squid + allowlist) →
// outer gateway (the host sandbox's gateway) → origin. The inner gateway is a
// TLS client of the outer proxy, which re-mints every origin certificate from
// its own CA, so the inner gateway must also trust that CA. Detection is
// automatic because a sandbox is fully described by the proxy its create
// pushed into /etc/environment; explicit env vars override for exotic hosts.
type NestedEgress struct {
	// ParentHost/Port are the upstream proxy the inner gateway chains to.
	ParentHost string
	ParentPort int
	// UpstreamCAPath is the CA file the outer proxy mints with ("" = none).
	UpstreamCAPath string
	// DNSUpstreams are resolvers reachable from THIS host, for the inner
	// gateway's dnsmasq to forward allowlisted names to. The public resolvers
	// are unreachable from inside a sandbox, so without this every allowlisted
	// name would NXDOMAIN inside the inner sandbox.
	DNSUpstreams []string
}

// Enabled reports whether this host is itself a sandbox (a parent proxy).
func (n NestedEgress) Enabled() bool { return n.ParentHost != "" }

// detectNestedEgress resolves the nested-egress facts for this host.
//
// Precedence: ASB_PARENT_PROXY (explicit) → the host's own proxy environment
// (what a sandbox's create pushed) → none (a normal host dials origins
// directly, so nothing chains and behaviour is unchanged).
//
// ASB_PARENT_PROXY_CA overrides the CA path; ASB_PARENT_DNS overrides the
// resolver list (comma-separated). Both are optional — the defaults are the
// shapes a sandbox actually has.
func detectNestedEgress() NestedEgress {
	raw := strings.TrimSpace(os.Getenv("ASB_PARENT_PROXY"))
	if raw == "" {
		// A sandbox's /etc/environment carries the gateway proxy (create step
		// sandbox-config). http(s)_proxy are already in the process env for
		// most shells; fall back to the file when they are not (e.g. a
		// non-login shell that never sourced /etc/environment).
		raw = firstProxy(os.Getenv("https_proxy"), os.Getenv("HTTPS_PROXY"), os.Getenv("http_proxy"), os.Getenv("HTTP_PROXY"))
		if raw == "" {
			raw = proxyFromEnvironmentFile(environmentFilePath())
		}
	}
	ne := NestedEgress{}
	if raw != "" {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			ne.ParentHost = u.Hostname()
			ne.ParentPort = 3128
			if p := u.Port(); p != "" {
				if n, err := strconv.Atoi(p); err == nil && n > 0 && n <= 65535 {
					ne.ParentPort = n
				}
			}
		}
	}
	if ne.ParentHost == "" {
		return NestedEgress{}
	}
	// CA: the outer gateway's CA lives where every asb guest installs it.
	ne.UpstreamCAPath = strings.TrimSpace(os.Getenv("ASB_PARENT_PROXY_CA"))
	if ne.UpstreamCAPath == "" {
		ne.UpstreamCAPath = "/usr/local/share/ca-certificates/asb-ca.crt"
	}
	// DNS: the outer gateway answers :53 on the same host as its proxy. That
	// resolver is the only one reachable from inside a sandbox.
	if v := strings.TrimSpace(os.Getenv("ASB_PARENT_DNS")); v != "" {
		for _, part := range strings.Split(v, ",") {
			if p := strings.TrimSpace(part); p != "" {
				ne.DNSUpstreams = append(ne.DNSUpstreams, p)
			}
		}
	} else {
		ne.DNSUpstreams = []string{ne.ParentHost}
	}
	return ne
}

// firstProxy returns the first non-empty value.
func firstProxy(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// envFileOverrideForTests repoints the /etc/environment read (tests).
var envFileOverrideForTests string

// environmentFilePath is the file the sandbox's create writes its proxy into.
func environmentFilePath() string {
	if envFileOverrideForTests != "" {
		return envFileOverrideForTests
	}
	return "/etc/environment"
}

// proxyFromEnvironmentFile reads http(s)_proxy from an /etc/environment-style
// KEY=VALUE file (the sandbox's baked proxy values).
func proxyFromEnvironmentFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	vals := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		vals[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	return firstProxy(vals["https_proxy"], vals["HTTPS_PROXY"], vals["http_proxy"], vals["HTTP_PROXY"])
}

// BuildHostProxy returns THIS host's egress proxy URL, or "" when the host
// dials origins directly.
//
// `asb build` creates the template VM with only the management NIC and no
// gateway, so the template's cloud-init has no per-sandbox proxy to use. On a
// host whose own egress is a proxy (a nested build) that means apt/npm dial
// origins and hit a blackhole, failing the build. The CLI passes this value
// into the template render so the guest's apt/environment get it.
//
// ASB_BUILD_PROXY overrides; otherwise the host's proxy environment decides —
// the same resolution detectNestedEgress uses, because both answer the same
// question ("how does THIS host reach origins?").
func BuildHostProxy() string {
	if v := strings.TrimSpace(os.Getenv("ASB_BUILD_PROXY")); v != "" {
		return v
	}
	raw := firstProxy(os.Getenv("https_proxy"), os.Getenv("HTTPS_PROXY"), os.Getenv("http_proxy"), os.Getenv("HTTP_PROXY"))
	if raw == "" {
		raw = proxyFromEnvironmentFile(environmentFilePath())
	}
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
		return raw
	}
	// A bare host:port value is accepted and normalised.
	if _, err := strconv.Atoi(strings.TrimSpace(strings.Split(raw, ":")[0])); err == nil {
		return "http://" + raw
	}
	return ""
}

// BuildHostProxyCA returns the build host's egress-proxy CA PEM, or "" when
// there is no proxy or its CA is unavailable.
//
// The proxy terminates TLS and re-mints origins' certificates from its own CA,
// so the TEMPLATE VM cannot verify anything without it. ASB_BUILD_PROXY_CA
// overrides the path; the default is where every asb guest installs it.
func BuildHostProxyCA() string {
	if proxyURLIsEmpty(BuildHostProxy()) {
		return ""
	}
	path := strings.TrimSpace(os.Getenv("ASB_BUILD_PROXY_CA"))
	if path == "" {
		path = "/usr/local/share/ca-certificates/asb-ca.crt"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

// proxyURLIsEmpty reports whether s carries no proxy URL.
func proxyURLIsEmpty(s string) bool { return strings.TrimSpace(s) == "" }
