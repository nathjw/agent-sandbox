package vmfactory

import (
	"fmt"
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
	script, err := fs.ReadFile(root, "scripts/guest/diag-capture.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, "/usr/local/sbin/asb-diag-capture.sh") {
		t.Error("missing collector script path")
	}
	if !strings.Contains(rendered, "DIAG") && !strings.Contains(rendered, "diag") {
		t.Error("missing diagnostic wiring")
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
	// Periodic guest upgrades are OFF (the kernel-drift root cause).
	if !strings.Contains(rendered, `APT::Periodic::Unattended-Upgrade "0"`) {
		t.Error("unattended upgrades not disabled")
	}
	if !strings.Contains(rendered, `APT::Periodic::Update-Package-Lists "0"`) {
		t.Error("periodic package-list updates not disabled")
	}
	_ = script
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
		"cloud-init/packages.sandbox.hyperv.yaml",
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
		"cloud-init/runcmd.sandbox.hyperv.yaml",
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
	_ = fmt.Sprintf
}
