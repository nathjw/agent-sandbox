// Package sandbox: per-sandbox files pushed to the sandbox VM over SSH:
// proxy env files, htpdate unit, CA trust,
// workspace disk prep invocation.
package sandbox

import (
	"context"
	"fmt"
	"strings"
)

// Configurator pushes the per-sandbox file set via the guest channel.
type Configurator struct {
	GatewayIP string
	Guest     Pusher
}

// Pusher is the sandbox-side guest channel surface (wired from internal/guest).
type Pusher interface {
	PushText(ctx context.Context, content []byte, finalPath, mode, owner string) error
	Exec(ctx context.Context, argv []string, timeout timeoutDur) (exit int, stdout, stderr string, err error)
	PushScript(ctx context.Context, scriptName string, args ...string) (exit int, stdout, stderr string, err error)
}

// timeoutDur aliases time.Duration without importing time here.
type timeoutDur = int64

// ProxyEnvFiles renders the proxy env file table (NO_PROXY fixed
// localhost,127.0.0.1).
//
// BOTH env cases are set everywhere: curl honors `http_proxy` ONLY in
// lowercase (uppercase HTTP_PROXY is ignored for http:// URLs — a deliberate
// CGI-security measure in curl), while `HTTPS_PROXY`/`NO_PROXY` work in both
// cases; other tools read one case or the other (wget/gem read lowercase,
// many Java/Go/Python tools read uppercase). Setting both cases makes every
// proxy-honoring tool route through the gateway regardless of its
// convention. The two cases carry the SAME value — NO_PROXY is also set in
// both cases for the same reason.
func (c *Configurator) proxyEnvFiles() []pushFile {
	gw := c.GatewayIP
	proxy := "http://" + gw + ":3128"
	ca := "/usr/local/share/ca-certificates/asb-ca.crt"
	return []pushFile{
		{path: "/etc/environment", mode: "0644", owner: "root:root", body: fmt.Sprintf(
			"http_proxy=%s\nhttps_proxy=%s\nHTTP_PROXY=%s\nHTTPS_PROXY=%s\nno_proxy=localhost,127.0.0.1\nNO_PROXY=localhost,127.0.0.1\n",
			proxy, proxy, proxy, proxy)},
		{path: "/etc/profile.d/proxy.sh", mode: "0755", owner: "root:root", body: fmt.Sprintf(
			"export http_proxy=%s\nexport https_proxy=%s\nexport HTTP_PROXY=%s\nexport HTTPS_PROXY=%s\nexport no_proxy=localhost,127.0.0.1\nexport NO_PROXY=localhost,127.0.0.1\n",
			proxy, proxy, proxy, proxy)},
		{path: "/etc/apt/apt.conf.d/95proxy", mode: "0644", owner: "root:root", body: fmt.Sprintf(
			"Acquire::http::Proxy \"%s\";\nAcquire::https::Proxy \"%s\";\n", proxy, proxy)},
		{path: "/etc/skel/.npmrc", mode: "0644", owner: "root:root", body: fmt.Sprintf(
			"proxy=%s\nhttps-proxy=%s\ncafile=%s\n", proxy, proxy, ca)},
		{path: "/etc/pip.conf", mode: "0644", owner: "root:root", body: fmt.Sprintf(
			"[global]\nproxy = %s\n", proxy)},
		{path: "/etc/systemd/system/docker.service.d/proxy.conf", mode: "0644", owner: "root:root", body: fmt.Sprintf(
			"[Service]\nEnvironment=\"http_proxy=%s\"\nEnvironment=\"https_proxy=%s\"\nEnvironment=\"HTTP_PROXY=%s\"\nEnvironment=\"HTTPS_PROXY=%s\"\nEnvironment=\"no_proxy=localhost,127.0.0.1\"\nEnvironment=\"NO_PROXY=localhost,127.0.0.1\"\n",
			proxy, proxy, proxy, proxy)},
		{path: "/home/agent/.docker/config.json", mode: "0644", owner: "agent:agent", body: fmt.Sprintf(
			`{"proxies":{"default":{"httpProxy":"%s","httpsProxy":"%s","noProxy":"localhost,127.0.0.1"}}}`+"\n", proxy, proxy)},
		{path: "/etc/systemd/system/asb-htpdate.service", mode: "0644", owner: "root:root", body: c.htpdateUnit()},
	}
}

type pushFile struct {
	path, mode, owner, body string
}

// htpdateUnit is the EXACT unit (hardware-validated flags; do not change
// without re-validation).
func (c *Configurator) htpdateUnit() string {
	return fmt.Sprintf(`[Unit]
Description=asb HTTP time synchronisation (via egress gateway)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/sbin/htpdate -F -l -s -m 300 -M 900 -P %s:3128 https://api.anthropic.com https://github.com https://mcr.microsoft.com
Restart=always
RestartSec=30
RuntimeMaxSec=900

[Install]
WantedBy=multi-user.target
`, c.GatewayIP)
}

// Apply pushes all per-sandbox files in the INSTALL ORDER: mkdirs FIRST → files
// → daemon-reload (one reload covers both units) → enable --now htpdate
// (best-effort) → RestartUnitIfPresent docker.
func (c *Configurator) Apply(ctx context.Context) error {
	files := c.proxyEnvFiles()
	// mkdirs FIRST
	mkdir := "sudo mkdir -p /etc/systemd/system/docker.service.d && sudo mkdir -p /home/agent/.docker && sudo chown agent:agent /home/agent/.docker && sudo chmod 0700 /home/agent/.docker"
	if _, _, _, err := c.Guest.Exec(ctx, rootBash(mkdir), 0); err != nil {
		return fmt.Errorf("proxy env mkdirs: %w", err)
	}
	for _, f := range files {
		if err := c.Guest.PushText(ctx, []byte(f.body), f.path, f.mode, f.owner); err != nil {
			return fmt.Errorf("push %s: %w", f.path, err)
		}
	}
	// one daemon-reload covers both units
	if _, _, _, err := c.Guest.Exec(ctx, rootBash("sudo systemctl daemon-reload"), 0); err != nil {
		return err
	}
	// enable --now htpdate (best-effort: warn + continue)
	if _, _, _, err := c.Guest.Exec(ctx, rootBash(
		"sudo systemctl enable --now asb-htpdate.service || true"), 0); err != nil {
		return fmt.Errorf("htpdate enable: %w", err)
	}
	// RestartUnitIfPresent docker (presence check first)
	if _, _, _, err := c.Guest.Exec(ctx, rootBash(
		"systemctl list-unit-files docker.service --no-legend --no-pager | grep -q docker && sudo systemctl restart docker || true"), 0); err != nil {
		return fmt.Errorf("docker restart: %w", err)
	}
	return nil
}

// ApplyCATrust pushes the CA cert + update-ca-certificates (mode 0444).
func (c *Configurator) ApplyCATrust(ctx context.Context, certPEM string) error {
	if err := c.Guest.PushText(ctx, []byte(certPEM), "/usr/local/share/ca-certificates/asb-ca.crt", "0444", "root:root"); err != nil {
		return fmt.Errorf("push CA: %w", err)
	}
	// --fresh, not the plain invocation: update-ca-certificates SKIPS a cert
	// whose file mtime is older than the existing bundle ("nothing to do"), and
	// a freshly-pushed CA routinely loses that race because the bundle was
	// written later by an earlier run. The result is a CA that is present and
	// valid but ABSENT from /etc/ssl/certs/ca-certificates.crt, so every tool
	// using the system store rejects the gateway's minted certs — observed live
	// as a two-layer chain that CONNECTed fine (200) and then stalled on TLS.
	_, _, _, err := c.Guest.Exec(ctx, rootBash("sudo update-ca-certificates --fresh"), 0)
	if err != nil {
		return err
	}
	// Assert the OUTCOME, not the exit code: the failure mode above is SILENT
	// (exit 0, "0 added"). The pushed cert's own subject must appear in the
	// bundle, so a future caching change cannot regress trust unnoticed.
	exit, _, stderr, err := c.Guest.Exec(ctx, rootBash(
		"openssl x509 -in /usr/local/share/ca-certificates/asb-ca.crt -outform PEM > /tmp/asb-ca-check.pem && "+
			"openssl verify -CAfile /etc/ssl/certs/ca-certificates.crt /tmp/asb-ca-check.pem >/dev/null 2>&1"), 0)
	if err == nil && exit != 0 {
		return fmt.Errorf("pushed CA is not trusted by the system bundle (verify failed, exit %d): %s", exit, stderr)
	}
	return err
}

// PrepDisks runs prepare-disks.sh as root with the 5 positional args
// (root-grow + label/mount/fstab/workspace_dir/owner).
func (c *Configurator) PrepDisks(ctx context.Context) error {
	exit, _, stderr, err := c.Guest.PushScript(ctx, "scripts/guest/prepare-disks.sh",
		"asb-data", "/data", "/etc/fstab", "/data/workspace", "agent:agent")
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("prepare-disks exit %d: %s", exit, stderr)
	}
	return nil
}

// EnsureWorkspaceDir mkdir -p's + chowns an empty workspace dir in-guest
// (the default workspace must be usable with NO host repo — the
// repo-install path creates the dir via the bundle clone, but the
// empty-workspace path has no other creator and exec/run cd into it).
// Idempotent: an existing dir passes through (the repo path clones into the
// empty dir git accepts). The path rides as the script's $1 (argv element —
// exec'd directly, no shell join, no quoting hazards).
func (c *Configurator) EnsureWorkspaceDir(ctx context.Context, inVmPath string) error {
	argv := append(rootBash(`sudo mkdir -p "$1" && sudo chown agent:agent "$1"`), inVmPath)
	if _, _, _, err := c.Guest.Exec(ctx, argv, 0); err != nil {
		return fmt.Errorf("workspace mkdir %s: %w", inVmPath, err)
	}
	return nil
}

// rootBash builds the shape-1 root argv (sudo bash -c <body> <name>).
func rootBash(body string) []string {
	return []string{"sudo", "bash", "-c", body, "asb-sandbox-config"}
}

// Summary renders the file table for debug output (never secrets here).
func (c *Configurator) Summary() string {
	var b strings.Builder
	for _, f := range c.proxyEnvFiles() {
		b.WriteString(f.path + "\n")
	}
	return b.String()
}
