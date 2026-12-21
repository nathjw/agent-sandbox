// Multi-generation base images: content-addressed acquisition per distro,
// offline fallback, the build gate that rebuilds templates onto a new base, and
// the sweep that reclaims a base no template parents.
package vmfactory

import (
	"context"
	"errors"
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

const (
	digestA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// stubRemote pins the upstream probe (no test may touch an image server).
func stubRemote(t *testing.T, sha string, err error) {
	t.Helper()
	restore := SetRemoteBaseProbeForTests(func(context.Context, distro.Distro) (string, string, error) {
		return sha, "image.img", err
	})
	t.Cleanup(restore)
}

// seedBase writes a base disk (+ optional sidecar) and returns its path.
func seedBase(t *testing.T, diskRoot, name, digest string) string {
	t.Helper()
	dir := filepath.Join(diskRoot, "base")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	if digest != "" {
		if err := os.WriteFile(p+".sha256", []byte(digest+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// The content-addressed name carries the distro stem and the digest's short
// form, so generations and distros never collide on disk.
func TestBaseNameForDigest(t *testing.T) {
	if got, want := BaseNameForDigest(distro.Ubuntu, digestA), "noble-server-cloudimg-amd64-aaaaaaaaaaaa.vhdx"; got != want {
		t.Errorf("ubuntu base name = %q, want %q", got, want)
	}
	if got, want := BaseNameForDigest(distro.Kali, digestB), "kali-cloud-genericcloud-amd64-bbbbbbbbbbbb.vhdx"; got != want {
		t.Errorf("kali base name = %q, want %q", got, want)
	}
	if got := BaseNameForDigest(distro.Ubuntu, "abc"); got != "noble-server-cloudimg-amd64-abc.vhdx" {
		t.Errorf("short digest name = %q", got)
	}
	if got, want := BasePathForDigest("/pool", distro.Kali, digestA), filepath.Join("/pool", "base", BaseNameForDigest(distro.Kali, digestA)); got != want {
		t.Errorf("BasePathForDigest = %q, want %q", got, want)
	}
}

// LocalBases is distro-scoped: an offline Ubuntu build must never pick up a
// Kali disk (and vice versa), and the newest of its own wins.
func TestLocalBasesIsDistroScoped(t *testing.T) {
	diskRoot := t.TempDir()
	ub := seedBase(t, diskRoot, BaseNameForDigest(distro.Ubuntu, digestA), digestA)
	seedBase(t, diskRoot, BaseNameForDigest(distro.Kali, digestB), digestB)

	got := LocalBases(diskRoot, distro.Ubuntu)
	if len(got) != 1 || got[0].Path != ub || got[0].Distro != distro.UbuntuID {
		t.Fatalf("ubuntu bases = %+v, want only %q", got, ub)
	}
	if got := LocalBases(diskRoot, distro.Kali); len(got) != 1 || got[0].Distro != distro.KaliID {
		t.Fatalf("kali bases = %+v", got)
	}
}

// A local base already holding the published digest is reused — no download,
// no conversion.
func TestEnsureBaseImageReusesCurrentLocalBase(t *testing.T) {
	diskRoot := t.TempDir()
	want := seedBase(t, diskRoot, BaseNameForDigest(distro.Ubuntu, digestA), digestA)
	stubRemote(t, strings.ToUpper(digestA), nil) // case-insensitive match

	b := &Builder{DiskRoot: diskRoot}
	base, acquired, err := b.EnsureBaseImage(context.Background(), distro.Ubuntu)
	if err != nil {
		t.Fatalf("EnsureBaseImage: %v", err)
	}
	if acquired {
		t.Error("acquired = true, want false (the local base is current)")
	}
	if base.Path != want {
		t.Errorf("base.Path = %q, want %q", base.Path, want)
	}
	if !strings.EqualFold(base.SHA256, digestA) {
		t.Errorf("base.SHA256 = %q", base.SHA256)
	}
}

// Offline: the upstream probe fails but a base exists, so the build proceeds on
// the NEWEST local image of that distro instead of failing.
func TestEnsureBaseImageOfflineUsesNewestLocal(t *testing.T) {
	diskRoot := t.TempDir()
	oldBase := seedBase(t, diskRoot, BaseNameForDigest(distro.Ubuntu, digestA), digestA)
	newBase := seedBase(t, diskRoot, "noble-server-cloudimg-amd64-bbbbbbbbbbbb.vhdx", digestB)
	oldT := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldBase, oldT, oldT); err != nil {
		t.Fatal(err)
	}
	stubRemote(t, "", errors.New("dial tcp: no route to host"))

	b := &Builder{DiskRoot: diskRoot}
	base, acquired, err := b.EnsureBaseImage(context.Background(), distro.Ubuntu)
	if err != nil {
		t.Fatalf("EnsureBaseImage offline with a local base must succeed: %v", err)
	}
	if acquired {
		t.Error("acquired = true, want false")
	}
	if base.Path != newBase {
		t.Errorf("base.Path = %q, want the newest local %q", base.Path, newBase)
	}
}

// A matching local disk and an offline fallback both avoid a download. Only
// the former supplies a new upstream observation.
func TestBuildCachesOnlySuccessfulBaseProbes(t *testing.T) {
	previous := state.RemoteImageInfo{SHA256: digestB, CheckedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		name    string
		prior   bool
		offline bool
	}{
		{"offline with known update", true, true},
		{"offline without prior check", false, true},
		{"online with matching local disk", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diskRoot, tplDir := baseSweepFixture(t)
			base := seedBase(t, diskRoot, BaseNameForDigest(distro.Ubuntu, digestA), digestA)
			const vm = "asb-sbx-template-123456"
			template := filepath.Join(tplDir, vm+".vhdx")
			writeFile(t, template)
			b := &Builder{
				Hyperv: &parentProvider{Provider: &recordingProvider{}, parents: map[string]string{template: base}},
				SSHKey: recordingGuestDeps{}, StateRoot: t.TempDir(), DiskRoot: diskRoot,
				ArtifactsFS: asb.ArtifactFS(), HostPubkey: proofPubkey,
			}
			const key = state.ImageKeySandbox
			info := &state.BuildInfo{}
			info.Set(key, &state.TemplateBuildInfo{
				TemplateVmName: vm, ContentHash: b.TemplateHashes(key)[key], BaseImageHash: digestA,
			})
			if tc.prior {
				info.Remote = map[string]*state.RemoteImageInfo{distro.UbuntuID: &previous}
			}
			store := state.NewBuildInfoStore(b.StateRoot)
			if err := store.Save(info); err != nil {
				t.Fatal(err)
			}
			if tc.offline {
				stubRemote(t, "", errors.New("offline"))
			} else {
				stubRemote(t, digestA, nil)
			}
			start := time.Now()
			if _, err := b.Build(context.Background(), BuildOptions{Images: []string{key}}); err != nil {
				t.Fatal(err)
			}
			saved, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			b.Nested = true
			if entry := saved.Get(key); entry.Nested || entry.AlternateContentHash != b.TemplateHashes(key)[key] || entry.AlternateContentHash == entry.ContentHash {
				t.Fatalf("cached template is missing the nested rendering: %+v", entry)
			}
			got := saved.Remote[distro.UbuntuID]
			switch {
			case !tc.offline:
				if got == nil || got.SHA256 != digestA || got.CheckedAt.Before(start) {
					t.Fatalf("successful probe failed to refresh observation: %+v", got)
				}
			case tc.prior:
				if got == nil || *got != previous || !saved.BaseImageStale(distro.UbuntuID) {
					t.Fatalf("offline build lost known update: %+v", got)
				}
			case got != nil:
				t.Fatalf("offline build invented an observation: %+v", got)
			}
		})
	}
}

// Offline with no base for THAT distro is a hard error even when another
// distro's base exists (never build a Kali template on an Ubuntu disk).
func TestEnsureBaseImageOfflineWithoutBaseFails(t *testing.T) {
	diskRoot := t.TempDir()
	seedBase(t, diskRoot, BaseNameForDigest(distro.Ubuntu, digestA), digestA)
	stubRemote(t, "", errors.New("no DNS"))
	b := &Builder{DiskRoot: diskRoot}
	if _, _, err := b.EnsureBaseImage(context.Background(), distro.Kali); err == nil {
		t.Fatal("expected an error when upstream is unreachable and no kali base exists")
	} else if !strings.Contains(err.Error(), "checksum list") {
		t.Errorf("error should name the checksum list: %v", err)
	}
}

// A template entry written before base tracking (BaseImageHash "") matches the
// legacy fixed-name base when that disk holds the resolved digest, and the
// digest is backfilled — a no-op build stays a no-op instead of rebuilding.
func TestTemplateBaseMatchesBackfillsLegacyEntry(t *testing.T) {
	diskRoot := t.TempDir()
	legacy, _ := BaseImagePaths(diskRoot)
	seedBase(t, diskRoot, filepath.Base(legacy), digestA)
	b := &Builder{DiskRoot: diskRoot}

	entry := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-1"}
	if !b.templateBaseMatches(entry, BaseImage{Path: legacy, SHA256: digestA}) {
		t.Error("legacy entry with the legacy base must match")
	}
	if entry.BaseImageHash != digestA {
		t.Errorf("BaseImageHash = %q, want the backfilled digest", entry.BaseImageHash)
	}
	entry2 := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-2"}
	if b.templateBaseMatches(entry2, BaseImage{Path: legacy, SHA256: digestB}) {
		t.Error("legacy entry must not match a different digest")
	}
	entry3 := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-3", BaseImageHash: digestB}
	if b.templateBaseMatches(entry3, BaseImage{Path: legacy, SHA256: digestA}) {
		t.Error("entry recorded on another base must not match")
	}
	entry4 := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-4", BaseImageHash: digestA}
	if !b.templateBaseMatches(entry4, BaseImage{Path: legacy, SHA256: digestA}) {
		t.Error("entry recorded on this base must match")
	}
}

// The image-key vocabulary maps distros to build-info keys and template names.
func TestImageKeyMapping(t *testing.T) {
	if got := SandboxImageKey(""); got != state.ImageKeySandbox {
		t.Errorf("SandboxImageKey(\"\") = %q", got)
	}
	if got := SandboxImageKey("ubuntu"); got != state.ImageKeySandbox {
		t.Errorf("SandboxImageKey(ubuntu) = %q", got)
	}
	if got := SandboxImageKey("kali"); got != "sandbox-kali" {
		t.Errorf("SandboxImageKey(kali) = %q", got)
	}
	if d, err := DistroForImageKey("sandbox-kali"); err != nil || d.ID != "kali" {
		t.Errorf("DistroForImageKey(sandbox-kali) = %+v, %v", d, err)
	}
	if d, err := DistroForImageKey(state.ImageKeyGateway); err != nil || d.ID != "ubuntu" {
		t.Errorf("gateway distro = %+v, %v", d, err)
	}
	if _, err := DistroForImageKey("sandbox-arch"); err == nil {
		t.Error("unknown distro key must fail")
	}
	if base, ok := TemplateBaseNameFor("sandbox-kali"); !ok || base != "asb-sbx-template-kali" {
		t.Errorf("kali template base = %q, %v", base, ok)
	}
	if base, ok := TemplateBaseNameFor(state.ImageKeyGateway); !ok || base != TemplateGatewayBaseName {
		t.Errorf("gateway template base = %q, %v", base, ok)
	}
	names := templateBaseNames()
	found := false
	for _, n := range names {
		if n == "asb-sbx-template-kali" {
			found = true
		}
	}
	if !found {
		t.Errorf("templateBaseNames() = %v, missing the kali base", names)
	}
}

// parentProvider answers DiskInfo with a fixed path→parent map.
type parentProvider struct {
	virt.Provider
	parents map[string]string
	err     error
}

func (p *parentProvider) ID() string { return "hyperv" }
func (p *parentProvider) DiskInfo(_ context.Context, paths ...string) (map[string]virt.DiskInfo, error) {
	if p.err != nil {
		return nil, p.err
	}
	out := map[string]virt.DiskInfo{}
	for _, path := range paths {
		if parent, ok := p.parents[path]; ok {
			out[path] = virt.DiskInfo{Parent: parent}
		}
	}
	return out, nil
}

// baseSweepFixture lays out a disk root with a template dir and base dir.
func baseSweepFixture(t *testing.T) (diskRoot, tplDir string) {
	t.Helper()
	diskRoot = t.TempDir()
	tplDir = TemplateDir(diskRoot)
	if err := os.MkdirAll(tplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return diskRoot, tplDir
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A base parented by a surviving template, and the bases this build resolved,
// are kept; an unreferenced generation is removed with its sidecar.
func TestSweepBaseImagesKeepsParentedAndCurrent(t *testing.T) {
	diskRoot, tplDir := baseSweepFixture(t)
	tpl := filepath.Join(tplDir, "asb-sbx-live-1.vhdx")
	writeFile(t, tpl)

	parented := seedBase(t, diskRoot, BaseNameForDigest(distro.Ubuntu, digestA), digestA)
	current := seedBase(t, diskRoot, BaseNameForDigest(distro.Kali, digestB), digestB)
	orphan := seedBase(t, diskRoot, "noble-server-cloudimg-amd64-cccccccccccc.vhdx",
		"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc")

	b := &Builder{
		DiskRoot: diskRoot,
		Hyperv:   &parentProvider{parents: map[string]string{tpl: parented}},
	}
	if err := b.SweepBaseImages(context.Background(), &state.BuildInfo{}, current); err != nil {
		t.Fatalf("SweepBaseImages: %v", err)
	}
	for _, keep := range []string{parented, parented + ".sha256", current, current + ".sha256"} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("sweep removed a protected file %s: %v", keep, err)
		}
	}
	for _, gone := range []string{orphan, orphan + ".sha256"} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("sweep kept an unreferenced file %s (err=%v)", gone, err)
		}
	}
}

// A failed parent scan must delete nothing (fail-safe: never strand a live
// template on a missing parent).
func TestSweepBaseImagesSkipsOnScanFailure(t *testing.T) {
	diskRoot, tplDir := baseSweepFixture(t)
	writeFile(t, filepath.Join(tplDir, "asb-sbx-live-1.vhdx"))
	base := seedBase(t, diskRoot, BaseNameForDigest(distro.Ubuntu, digestA), digestA)

	b := &Builder{DiskRoot: diskRoot, Hyperv: &parentProvider{err: errors.New("pwsh failed")}}
	if err := b.SweepBaseImages(context.Background(), &state.BuildInfo{}); err == nil {
		t.Fatal("expected the scan failure to surface")
	}
	if _, err := os.Stat(base); err != nil {
		t.Errorf("sweep deleted a base after a failed scan: %v", err)
	}
}

// A sidecar whose disk is gone (interrupted acquisition) is cleaned up.
func TestSweepBaseImagesRemovesDanglingSidecar(t *testing.T) {
	diskRoot, tplDir := baseSweepFixture(t)
	writeFile(t, filepath.Join(tplDir, "asb-sbx-live-1.vhdx"))
	baseDir := filepath.Join(diskRoot, "base")
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(baseDir, "noble-server-cloudimg-amd64-deadbeefdead.sha256")
	if err := os.WriteFile(dangling, []byte(digestA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &Builder{DiskRoot: diskRoot, Hyperv: &parentProvider{}}
	if err := b.SweepBaseImages(context.Background(), &state.BuildInfo{}); err != nil {
		t.Fatalf("SweepBaseImages: %v", err)
	}
	if _, err := os.Stat(dangling); !os.IsNotExist(err) {
		t.Errorf("dangling sidecar survived the sweep (err=%v)", err)
	}
}

// The CURRENT published base must survive a sweep that has no in-memory view:
// SweepAfterDelete passes nil, and a nil view used to skip the "current
// published image" protection — so deleting the LAST sandbox deleted the
// freshly downloaded base and forced a re-download.
func TestSweepBaseImagesLoadsBuildInfoWhenNil(t *testing.T) {
	diskRoot, tplDir := baseSweepFixture(t)
	stateRoot := t.TempDir()
	current := seedBase(t, diskRoot, BaseNameForDigest(distro.Kali, digestA), digestA)
	old := seedBase(t, diskRoot, BaseNameForDigest(distro.Kali, digestB), digestB)

	bi := &state.BuildInfo{
		Images: map[string]*state.TemplateBuildInfo{},
		Remote: map[string]*state.RemoteImageInfo{
			distro.KaliID: {SHA256: digestA, CheckedAt: time.Now()},
		},
	}
	if err := state.NewBuildInfoStore(stateRoot).Save(bi); err != nil {
		t.Fatal(err)
	}
	_ = tplDir // no templates survive: the last sandbox was just deleted

	b := &Builder{StateRoot: stateRoot, DiskRoot: diskRoot, Hyperv: &parentProvider{}}
	if err := b.SweepBaseImages(context.Background(), nil); err != nil {
		t.Fatalf("SweepBaseImages: %v", err)
	}
	if _, err := os.Stat(current); err != nil {
		t.Errorf("the current published base was deleted by a nil-view sweep: %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("a superseded, unreferenced base survived (err=%v)", err)
	}
}
