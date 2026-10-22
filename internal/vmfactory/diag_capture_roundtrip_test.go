package vmfactory

import (
	"strings"
	"testing"

	asb "asb"
	"asb/internal/state"

	"gopkg.in/yaml.v3"
)

// TestRenderedDiagScriptRoundTrips proves the collector survives the
// cloud-init round trip: the rendered YAML parses, and the write_files entry
// for the collector contains the exact embedded script (block-scalar
// indentation, no truncation). A broken round trip would ship a truncated
// script to every clone.
func TestRenderedDiagScriptRoundTrips(t *testing.T) {
	root := asb.ArtifactFS()
	rendered, _, err := ExpandTemplate(root, state.ImageKeySandbox, "sandbox-template.user-data.yaml.template", proofPubkey, "hyperv")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		WriteFiles []struct {
			Path    string `yaml:"path"`
			Content string `yaml:"content"`
		} `yaml:"write_files"`
		Runcmd []any `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
		t.Fatalf("rendered cloud-config is not valid YAML: %v", err)
	}
	var got string
	for _, f := range doc.WriteFiles {
		if f.Path == "/usr/local/sbin/asb-diag-capture.sh" {
			got = f.Content
		}
	}
	if got == "" {
		t.Fatal("collector script write_files entry missing")
	}
	want, err := asb.ArtifactFS().Open("scripts/guest/diag-capture.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer want.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := want.Read(buf)
		if n > 0 {
			sb.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	// The YAML block scalar drops the trailing newline; compare trimmed.
	if strings.TrimRight(got, "\n") != strings.TrimRight(sb.String(), "\n") {
		t.Errorf("collector content drifted through the cloud-init round trip:\n got %d bytes\nwant %d bytes", len(got), len(sb.String()))
	}
	// The systemd units must be present as content too.
	unitPaths := map[string]bool{}
	for _, f := range doc.WriteFiles {
		unitPaths[f.Path] = true
	}
	for _, p := range []string{
		"/etc/systemd/system/asb-diag-capture.service",
		"/etc/systemd/system/asb-diag-capture.timer",
	} {
		if !unitPaths[p] {
			t.Errorf("missing unit %q", p)
		}
	}
	// runcmd must arm the timer (and nothing more exotic).
	found := false
	for _, c := range doc.Runcmd {
		if s, ok := c.(string); ok && strings.Contains(s, "asb-diag-capture.timer") {
			found = true
		}
	}
	if !found {
		t.Error("runcmd does not arm the collector timer")
	}
}
