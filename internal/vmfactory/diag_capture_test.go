package vmfactory

import (
	"io/fs"
	"strings"
	"testing"

	asb "asb"
	"asb/internal/state"

	"gopkg.in/yaml.v3"
)

// The sandbox template bakes the guest diagnostic collector (script + conf +
// systemd units) and disables periodic guest upgrades. Both are load-bearing:
// the collector is the only evidence path from a wedged guest (no SSH), and
// the upgrade pin prevents the kernel/cloud-tools drift that wedges the KVP
// channel in the first place.
func TestSandboxTemplateBakesDiagCapture(t *testing.T) {
	root := asb.ArtifactFS()
	rendered, _, err := ExpandTemplate(root, state.ImageKeySandbox, "sandbox-template.user-data.yaml.template", proofPubkey, "hyperv")
	if err != nil {
		t.Fatal(err)
	}
	// Valid YAML: the write_files/runcmd slots must parse.
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
		t.Fatalf("render is not valid YAML: %v", err)
	}
	// The collector script is the embedded artifact, byte-for-byte.
	if _, err := fs.ReadFile(root, "scripts/guest/diag-capture.sh"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, "/usr/local/sbin/asb-diag-capture.sh") {
		t.Error("missing collector script path")
	}
	// Every write_files entry the collector needs is present.
	paths := writeFilePaths(t, doc)
	for _, want := range []string{
		"/usr/local/sbin/asb-diag-capture.sh",
		"/etc/asb/diag.conf",
		"/etc/systemd/system/asb-diag-capture.service",
		"/etc/systemd/system/asb-diag-capture.timer",
		"/etc/apt/apt.conf.d/20auto-upgrades",
	} {
		if !paths[want] {
			t.Errorf("missing write_files entry %q", want)
		}
	}
	// The script body is embedded (not merely referenced).
	if !strings.Contains(rendered, "asb-diag-capture.sh — bounded guest diagnostic snapshot") {
		t.Error("collector script body not embedded")
	}
	// The timer is armed at template build (clones inherit the enablement).
	if !strings.Contains(rendered, "systemctl enable asb-diag-capture.timer") {
		t.Error("timer not armed in runcmd")
	}
	// CRITICAL: the service must NOT carry ConditionPathIsMountPoint=/data.
	// A fresh clone's workspace disk is attached by the create pipeline
	// minutes AFTER boot, so the condition latches the boot capture as
	// "skipped" for that tick — exactly the case the collector exists for
	// (2026-10-23 live check: the recreated sandbox's boot capture was
	// skipped). The script owns the wait/skip decision instead.
	if strings.Contains(rendered, "ConditionPathIsMountPoint=/data") {
		t.Errorf("service must not gate on /data being mounted at start: the create pipeline mounts it minutes after boot (the boot capture would latch skipped)")
	}
	// The script's bounded wait covers the fstab race.
	scriptBody, _ := fs.ReadFile(root, "scripts/guest/diag-capture.sh")
	if !strings.Contains(string(scriptBody), "mountpoint -q /data") {
		t.Error("collector must wait for /data itself")
	}
	// The wait must outlast the create pipeline, which mounts the workspace
	// disk minutes after boot (2026-10-23 measurement: ~188 s). A shorter
	// budget expires just before the mount and silently loses the boot
	// capture (the 120 s budget did exactly that, 1 s early).
	for _, want := range []string{"seq 1 300", "TimeoutStartSec=360"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("boot-capture budget too small: missing %q (create mounts /data ~188 s into boot)", want)
		}
	}
	// Periodic guest upgrades are OFF (the kernel-drift root cause).
	if !strings.Contains(rendered, `APT::Periodic::Unattended-Upgrade "0"`) {
		t.Error("unattended upgrades not disabled")
	}
	if !strings.Contains(rendered, `APT::Periodic::Update-Package-Lists "0"`) {
		t.Error("periodic package-list updates not disabled")
	}
}

// The gateway template disables self-upgrades too (the same KVP dispatcher
// runs there; a gateway that boots a kernel without cloud-tools reports no IP
// and asb cannot reach squid readiness).
func TestGatewayTemplateDisablesSelfUpgrades(t *testing.T) {
	root := asb.ArtifactFS()
	rendered, _, err := ExpandTemplate(root, state.ImageKeyGateway, "gateway-template.user-data.yaml.template", proofPubkey, "hyperv")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, `APT::Periodic::Unattended-Upgrade "0"`) {
		t.Error("gateway: unattended upgrades not disabled")
	}
}

// TestPinnedDownloadsUseImmutableURLs is a supply-chain guard: every
// sha256-pinned download in the sandbox template must use a URL that is
// immutable for that version. rustup's /dist/ path always serves the LATEST
// rustup-init, so pinning a hash against it silently breaks the whole
// template build whenever upstream publishes a release (2026-10-23: the
// `sha256sum --check` failed inside runcmd and cloud-init reported
// scripts_user failure). The /archive/<version>/ path is immutable.
func TestPinnedDownloadsUseImmutableURLs(t *testing.T) {
	root := asb.ArtifactFS()
	rendered, _, err := ExpandTemplate(root, state.ImageKeySandbox, "sandbox-template.user-data.yaml.template", proofPubkey, "hyperv")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered, "rustup/dist/") {
		t.Error("rustup download uses the mutable /dist/ path; pin an /archive/<version>/ URL instead")
	}
	if !strings.Contains(rendered, "rustup/archive/1.29.0/") {
		t.Error("rustup download must pin an explicit archive version")
	}
	// The Go tarball URL is versioned (immutable); assert it stays so.
	if !strings.Contains(rendered, "go1.27.1.linux-${goarch}.tar.gz") {
		t.Error("Go tarball URL must carry an explicit version")
	}
	// Both pinned hashes are present (a sha256sum --check with no hash set
	// would fail closed anyway, but pin the values explicitly).
	for _, want := range []string{
		"rsha=4acc9acc76d5079515b46346a485974457b5a79893cfb01112423c89aeb5aa10",
		"rsha=9732d6c5e2a098d3521fca8145d826ae0aaa067ef2385ead08e6feac88fa5792",
		"gosha=63d339f0da5ab53635a56f2490a7984dfe12dfcff22ad749f63edaf590168445",
		"gosha=3450b45a3f9ee8568792736a5c5e70a1f2e9b36c35a8f74958c03e51d7d92bec",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("missing pinned hash %q", want)
		}
	}
}

// writeFilePaths returns the set of write_files paths in a rendered doc.
func writeFilePaths(t *testing.T, doc map[string]any) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	wf, ok := doc["write_files"].([]any)
	if !ok {
		t.Fatal("render has no write_files list")
	}
	for _, e := range wf {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		if p, ok := m["path"].(string); ok {
			out[p] = true
		}
	}
	if len(out) == 0 {
		t.Fatal("write_files list is empty")
	}
	return out
}

// TestHyperVKVPCloudToolsMetapackage pins the root-cause fix: the Hyper-V
// fragments install linux-cloud-tools-virtual (the metapackage tracking
// future kernels) IN ADDITION to the runcmd install matched to the running
// kernel. Dropping either half re-opens the wedge: no metapackage → a kernel
// upgrade leaves the dispatcher without a daemon; no runcmd install → the
// template's own kernel has no daemon.
func TestHyperVKVPCloudToolsMetapackage(t *testing.T) {
	root := asb.ArtifactFS()
	for _, f := range []string{
		"cloud-init/packages.sandbox.ubuntu.hyperv.yaml",
		"cloud-init/packages.gateway.hyperv.yaml",
	} {
		b, err := fs.ReadFile(root, f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if !strings.Contains(string(b), "linux-cloud-tools-virtual") {
			t.Errorf("%s: missing linux-cloud-tools-virtual (future-kernel coverage)", f)
		}
	}
	for _, f := range []string{
		"cloud-init/runcmd.sandbox.ubuntu.hyperv.yaml",
		"cloud-init/runcmd.gateway.hyperv.yaml",
	} {
		b, err := fs.ReadFile(root, f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if !strings.Contains(string(b), `linux-cloud-tools-$(uname -r)`) {
			t.Errorf("%s: missing running-kernel cloud-tools install", f)
		}
	}
}

// TestDiagCaptureScriptContract pins the collector's behavioural contract:
// the per-sandbox switch, persistent target, bounded footprint, and the
// wedge markers a future diagnoser depends on.
func TestDiagCaptureScriptContract(t *testing.T) {
	root := asb.ArtifactFS()
	b, err := fs.ReadFile(root, "scripts/guest/diag-capture.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		"/etc/asb/diag.conf",                  // per-sandbox switch
		`[ "${ENABLED:-1}" = "1" ] || exit 0`, // disabled = silent no-op
		"/data/logs/diag",                     // persistent target
		"mountpoint -q /data",                 // boot race guard
		"KEEP",                                // rotation
		"hv-kvp-daemon",                       // the guest-IP channel
		"/usr/lib/linux-tools/$kver/hv_kvp_daemon", // the wedge signature
		"wrapper_exit",     // dispatcher verdict
		"next-boot kernel", // future-boot detection
		"20auto-upgrades",  // drift provenance
		"ip -br addr",      // mgmt/DHCP evidence
	} {
		if !strings.Contains(s, want) {
			t.Errorf("collector missing %q", want)
		}
	}
	// Never print secrets: no token/key material is read by the collector.
	for _, banned := range []string{"asb-allowlist", "secret.conf", "id_ed25519", "age.key", "asb-ca.pem"} {
		if strings.Contains(s, banned) {
			t.Errorf("collector must not read secret material %q", banned)
		}
	}
}

// TestUVUsesImmutableGitHubRelease pins uv's install source.
//
// The astral.sh installer is a 301 to releases.astral.sh (a separate CDN), so
// an egress policy allowing astral.sh alone lets the redirect through and 403s
// the body — `curl: (22) 403` aborts the whole template build (observed
// 2026-10-23). It ALSO always resolves "latest", so the template body changes
// whenever upstream publishes, which defeats hash-driven freshness.
//
// The replacement pins an immutable github.com release path plus a sha256, so
// the downloaded bytes are fixed for a given version.
func TestUVUsesImmutableGitHubRelease(t *testing.T) {
	root := asb.ArtifactFS()
	rendered, _, err := ExpandTemplate(root, state.ImageKeySandbox, "sandbox-template.user-data.yaml.template", proofPubkey, "hyperv")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered, "astral.sh/uv/install.sh") {
		t.Error("uv still installs via astral.sh/install.sh — that 301s to a CDN host and tracks latest")
	}
	if !strings.Contains(rendered, "github.com/astral-sh/uv/releases/download/") {
		t.Error("uv install is not pinned to an immutable github release path")
	}
	// The sha256 check must guard the download (a hash for each arch).
	for _, sha := range []string{
		"f68d291c75783122dad58ab77def0e13f3233f358731db5d6d7e8715603b928f",
		"4bb69cf95ed13f23713bb7bc09f241896ea0c75b7c557e615a20604b82f9c403",
	} {
		if !strings.Contains(rendered, sha) {
			t.Errorf("uv sha256 %s missing — the tarball is not verified", sha[:12])
		}
	}
	if !strings.Contains(rendered, "sha256sum --check") {
		t.Error("uv download is not sha256-verified")
	}
}
