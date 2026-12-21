package vmfactory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asb "asb"
	"asb/internal/distro"
	"asb/internal/state"
	"asb/internal/virt"
)

// TestBuildHonoursBuilderNestedWithEmptyOptions pins the exact CLI bug that
// shipped a lean template from `asb new --nested`.
//
// `asb new --nested` set Builder.Nested (read by the build-if-changed gate)
// and then called BuildWithGuests(ctx, BuildOptions{}, ...). Build consulted
// ONLY BuildOptions.Nested, so it rendered the LEAN body while the gate had
// hashed the NESTED one — the template had no KVM userspace, yet every later
// run believed it was current and skipped the rebuild that would have fixed it.
//
// This drives the REAL Build path. The provider stub fails at CreateVM (no VM
// is ever made) but the assertion runs on the body captured at the seed-ISO
// write, so a skip cannot hide a regression.
func TestBuildHonoursBuilderNestedWithEmptyOptions(t *testing.T) {
	for _, tc := range []struct {
		name          string
		optsNested    bool
		builderNested bool
		wantNested    bool
	}{
		{"neither", false, false, false},
		{"options only", true, false, true},
		{"builder only (the CLI bug)", false, true, true},
		{"both", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordingProvider{}
			var captured string
			seedCaptureForTests = func(body string) { captured = body }
			t.Cleanup(func() { seedCaptureForTests = nil })

			diskRoot := t.TempDir()
			// Pre-seed a base image whose sidecar matches the stubbed upstream
			// digest, so EnsureBaseImage finds it current and never downloads
			// (the build then reaches the render). The probe is stubbed: a test
			// must not touch the image server.
			const stubDigest = "1111111111111111111111111111111111111111111111111111111111111111"
			basePath := BasePathForDigest(diskRoot, distro.Ubuntu, stubDigest)
			if err := os.MkdirAll(filepath.Dir(basePath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(basePath, []byte("stub"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(basePath+".sha256", []byte(stubDigest+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			restoreProbe := SetRemoteBaseProbeForTests(func(context.Context, distro.Distro) (string, string, error) {
				return stubDigest, "resolute-server-cloudimg-amd64.img", nil
			})
			t.Cleanup(restoreProbe)
			b := &Builder{
				Hyperv:      rec,
				SSHKey:      recordingGuestDeps{},
				StateRoot:   t.TempDir(),
				DiskRoot:    diskRoot,
				ArtifactsFS: asb.ArtifactFS(),
				HostPubkey:  proofPubkey,
				Version:     "test",
				Nested:      tc.builderNested,
			}
			// Only the sandbox image (the gateway body is irrelevant here).
			_, err := b.Build(context.Background(), BuildOptions{
				Images: []string{state.ImageKeySandbox},
				Nested: tc.optsNested,
			})
			if err == nil {
				t.Fatal("expected the provider stub to fail the build")
			}
			if !strings.Contains(err.Error(), "reached CreateVM") {
				t.Fatalf("build failed before reaching the render: %v", err)
			}
			if captured == "" {
				t.Fatal("seed body was not captured — the render never ran")
			}
			hasToolchain := strings.Contains(captured, "\n  - qemu-system-x86")
			if hasToolchain != tc.wantNested {
				t.Errorf("rendered body hasToolchain=%v, want %v (opts=%v builder=%v)",
					hasToolchain, tc.wantNested, tc.optsNested, tc.builderNested)
			}
		})
	}
}

// recordingProvider fails at the first real provider call so no VM is created.
type recordingProvider struct {
	virt.Provider
}

func (r *recordingProvider) ID() string                { return "hyperv" }
func (r *recordingProvider) GuestAgentPackage() string { return "" }
func (r *recordingProvider) DNSDomain() string         { return "" }
func (r *recordingProvider) MgmtNetworkName() string   { return "Default Switch" }
func (r *recordingProvider) PrivateNetworkName(id string) string {
	return "asb-net-" + id
}
func (r *recordingProvider) NestedVirtSupported(context.Context) (bool, error) {
	return true, nil
}
func (r *recordingProvider) Probe(context.Context) error { return nil }
func (r *recordingProvider) DestroyVM(context.Context, string) error {
	return fmt.Errorf("stub: not exercised")
}
func (r *recordingProvider) ListVMs(context.Context, string) ([]string, error) {
	return nil, nil
}

func (r *recordingProvider) CreateVM(context.Context, virt.VMSpec) error {
	return fmt.Errorf("stub: reached CreateVM")
}

// recordingGuestDeps satisfies GuestDeps without a guest.
type recordingGuestDeps struct{}

func (recordingGuestDeps) WaitSSH(context.Context, string, time.Duration) error {
	return nil
}
func (recordingGuestDeps) WaitCloudInit(context.Context, string, time.Duration) (bool, bool, string, error) {
	return true, false, "", nil
}
func (recordingGuestDeps) FinalizeTemplate(context.Context, string, string) error { return nil }

func TestUbuntuVariantSwitches(t *testing.T) {
	first := time.Now().UTC()
	lean := &state.TemplateBuildInfo{ContentHash: "lean", BaseImageHash: "base", BuiltAt: first}
	nested := &state.TemplateBuildInfo{ContentHash: "nested", BaseImageHash: "base", BuiltAt: first.Add(time.Hour)}
	recordUbuntuVariant(nested, lean, true, "lean", false)
	if !nested.Nested || nested.AlternateContentHash != "lean" || !nested.EquivalentSince.Equal(first) {
		t.Fatalf("switch to nested: %+v", nested)
	}
	back := &state.TemplateBuildInfo{ContentHash: "lean", BaseImageHash: "base", BuiltAt: first.Add(2 * time.Hour)}
	recordUbuntuVariant(back, nested, false, "nested", false)
	if back.Nested || !back.EquivalentSince.Equal(first) {
		t.Fatalf("switch to standard: %+v", back)
	}
	for _, tc := range []struct {
		base, alternate string
		force           bool
	}{
		{"new", "nested", false}, {"base", "nested-fix", false}, {"base", "nested", true},
	} {
		next := &state.TemplateBuildInfo{ContentHash: "lean", BaseImageHash: tc.base}
		recordUbuntuVariant(next, nested, false, tc.alternate, tc.force)
		if !next.EquivalentSince.IsZero() {
			t.Errorf("missed substantive change: %+v", tc)
		}
	}
}
