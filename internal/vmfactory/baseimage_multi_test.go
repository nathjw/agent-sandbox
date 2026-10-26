// Multi-generation base images: content-addressed acquisition, offline
// fallback, the build gate that rebuilds templates onto a new base, and the
// sweep that reclaims a base no template parents.
package vmfactory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"asb/internal/state"
	"asb/internal/virt"
)

const (
	digestA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// stubRemote pins the upstream probe (no test may touch the image server).
func stubRemote(t *testing.T, sha string, err error) {
	t.Helper()
	prev := fetchRemoteBaseSHA256
	fetchRemoteBaseSHA256 = func(context.Context) (string, error) { return sha, err }
	t.Cleanup(func() { fetchRemoteBaseSHA256 = prev })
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

// The content-addressed name carries the digest's short form and keeps the
// legacy prefix, so a new generation never collides with the fixed-name base.
func TestBaseNameForDigest(t *testing.T) {
	if got, want := BaseNameForDigest(digestA), "noble-server-cloudimg-amd64-aaaaaaaaaaaa.vhdx"; got != want {
		t.Errorf("BaseNameForDigest = %q, want %q", got, want)
	}
	// short/odd digests pass through without panicking
	if got := BaseNameForDigest("abc"); got != "noble-server-cloudimg-amd64-abc.vhdx" {
		t.Errorf("short digest name = %q", got)
	}
	if got, want := BasePathForDigest("/pool", digestA), filepath.Join("/pool", "base", BaseNameForDigest(digestA)); got != want {
		t.Errorf("BasePathForDigest = %q, want %q", got, want)
	}
}

// A local base already holding the published digest is reused — no download,
// no conversion, and the legacy fixed-name path stays exactly where it is
// (existing templates parent it by path).
func TestEnsureBaseImageReusesCurrentLocalBase(t *testing.T) {
	diskRoot := t.TempDir()
	legacy, _ := BaseImagePaths(diskRoot)
	seedBase(t, diskRoot, filepath.Base(legacy), digestA)
	stubRemote(t, strings.ToUpper(digestA), nil) // case-insensitive match

	b := &Builder{DiskRoot: diskRoot}
	base, acquired, err := b.EnsureBaseImage(context.Background())
	if err != nil {
		t.Fatalf("EnsureBaseImage: %v", err)
	}
	if acquired {
		t.Error("acquired = true, want false (the local base is current)")
	}
	if base.Path != legacy {
		t.Errorf("base.Path = %q, want the legacy path %q", base.Path, legacy)
	}
	if !strings.EqualFold(base.SHA256, digestA) {
		t.Errorf("base.SHA256 = %q", base.SHA256)
	}
}

// Offline: the upstream probe fails but a base exists, so the build proceeds on
// the NEWEST local image (mtime order) instead of failing.
func TestEnsureBaseImageOfflineUsesNewestLocal(t *testing.T) {
	diskRoot := t.TempDir()
	oldBase := seedBase(t, diskRoot, "noble-server-cloudimg-amd64-aaaaaaaaaaaa.vhdx", digestA)
	newBase := seedBase(t, diskRoot, "noble-server-cloudimg-amd64-bbbbbbbbbbbb.vhdx", digestB)
	oldT := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldBase, oldT, oldT); err != nil {
		t.Fatal(err)
	}
	stubRemote(t, "", errors.New("dial tcp: no route to host"))

	b := &Builder{DiskRoot: diskRoot}
	base, acquired, err := b.EnsureBaseImage(context.Background())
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

// Offline with no base at all is a hard error (nothing to build from).
func TestEnsureBaseImageOfflineWithoutBaseFails(t *testing.T) {
	stubRemote(t, "", errors.New("no DNS"))
	b := &Builder{DiskRoot: t.TempDir()}
	if _, _, err := b.EnsureBaseImage(context.Background()); err == nil {
		t.Fatal("expected an error when upstream is unreachable and no base exists")
	} else if !strings.Contains(err.Error(), "checksum list") {
		t.Errorf("error should name the checksum list: %v", err)
	}
}

// A template entry written before base tracking (BaseImageHash "") matches the
// legacy base when that disk holds the resolved digest, and the digest is
// backfilled — a no-op build stays a no-op instead of rebuilding once.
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
	// a different digest on the legacy disk is NOT a match
	entry2 := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-2"}
	if b.templateBaseMatches(entry2, BaseImage{Path: legacy, SHA256: digestB}) {
		t.Error("legacy entry must not match a different digest")
	}
	// an entry with a recorded, different base never matches
	entry3 := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-3", BaseImageHash: digestB}
	if b.templateBaseMatches(entry3, BaseImage{Path: legacy, SHA256: digestA}) {
		t.Error("entry recorded on another base must not match")
	}
	// the same recorded base matches
	entry4 := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-4", BaseImageHash: digestA}
	if !b.templateBaseMatches(entry4, BaseImage{Path: legacy, SHA256: digestA}) {
		t.Error("entry recorded on this base must match")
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

// A base parented by a surviving template, and the base this build resolved,
// are kept; an unreferenced generation is removed with its sidecar.
func TestSweepBaseImagesKeepsParentedAndCurrent(t *testing.T) {
	diskRoot, tplDir := baseSweepFixture(t)
	tpl := filepath.Join(tplDir, "asb-sbx-live-1.vhdx")
	writeFile(t, tpl)

	parented := seedBase(t, diskRoot, "noble-server-cloudimg-amd64-aaaaaaaaaaaa.vhdx", digestA)
	current := seedBase(t, diskRoot, "noble-server-cloudimg-amd64-bbbbbbbbbbbb.vhdx", digestB)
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
	base := seedBase(t, diskRoot, "noble-server-cloudimg-amd64-aaaaaaaaaaaa.vhdx", digestA)

	b := &Builder{DiskRoot: diskRoot, Hyperv: &parentProvider{err: errors.New("pwsh failed")}}
	if err := b.SweepBaseImages(context.Background(), &state.BuildInfo{}, ""); err == nil {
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
	if err := b.SweepBaseImages(context.Background(), &state.BuildInfo{}, ""); err != nil {
		t.Fatalf("SweepBaseImages: %v", err)
	}
	if _, err := os.Stat(dangling); !os.IsNotExist(err) {
		t.Errorf("dangling sidecar survived the sweep (err=%v)", err)
	}
}
