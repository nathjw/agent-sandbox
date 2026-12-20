package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"asb/internal/harnesses"
)

func testBundle(t *testing.T, headers ...*tar.Header) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "host.tar.gz")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tarball := tar.NewWriter(gz)
	for _, h := range headers {
		if err := tarball.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tarball.Write(bytes.Repeat([]byte("x"), int(h.Size))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tarball.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestHarnessBundleArchiveBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header *tar.Header
		bad    bool
	}{
		{"regular", &tar.Header{Name: "resources/daemon/ao", Mode: 0755, Typeflag: tar.TypeReg, Size: 1}, false},
		{"traversal", &tar.Header{Name: "resources/../../escape", Mode: 0644, Typeflag: tar.TypeReg}, true},
		{"absolute", &tar.Header{Name: "/resources/file", Mode: 0644, Typeflag: tar.TypeReg}, true},
		{"escaping-link", &tar.Header{Name: "resources/link", Linkname: "../../escape", Mode: 0777, Typeflag: tar.TypeSymlink}, true},
		{"internal-link", &tar.Header{Name: "resources/bin/link", Linkname: "../target", Mode: 0777, Typeflag: tar.TypeSymlink}, false},
		{"hardlink", &tar.Header{Name: "resources/link", Linkname: "resources/file", Typeflag: tar.TypeLink}, true},
		{"setuid", &tar.Header{Name: "resources/file", Mode: 04755, Typeflag: tar.TypeReg}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateHarnessArchive(testBundle(t, tc.header))
			if (err != nil) != tc.bad {
				t.Fatalf("error=%v expected rejection=%v", err, tc.bad)
			}
		})
	}
	_, err := validateHarnessArchive(testBundle(t, &tar.Header{Name: "resources/file", Typeflag: tar.TypeReg}, &tar.Header{Name: "resources/file", Typeflag: tar.TypeReg}))
	if err == nil {
		t.Fatal("accepted duplicate archive path")
	}
}

func TestHarnessBundleOptionValidation(t *testing.T) {
	m := &harnesses.Manifest{Name: "test"}
	if ValidateHarnessBundleOptions(m, LoadOptions{BundlePath: "file"}) == nil {
		t.Fatal("accepted unsupported bundle")
	}
	m.Bundle = &harnesses.BundleSpec{}
	for _, opts := range []LoadOptions{{BundlePath: "file", Rollback: true}, {Rollback: true, Reseed: true}, {Rollback: true, ForceInstall: true}} {
		if ValidateHarnessBundleOptions(m, opts) == nil {
			t.Fatalf("accepted %#v", opts)
		}
	}
	if err := ValidateHarnessBundleOptions(m, LoadOptions{BundlePath: "file"}); err != nil {
		t.Fatal(err)
	}
}

func TestHarnessBundleCacheAndGuestStaging(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	archive := testBundle(t, &tar.Header{Name: "resources/daemon/ao", Mode: 0755, Typeflag: tar.TypeReg, Size: 1})
	cached, digest, err := cacheHarnessBundle(t.TempDir(), archive)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cached)
	if err != nil {
		t.Fatal(err)
	}
	if digest != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatal("cached checksum mismatch")
	}
	root := guestTempDir(t)
	command := exec.Command(python, "-c", stageHarnessBundlePython, cached, root, digest, "resources/daemon/ao")
	result, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("stage: %v %s", err, result)
	}
	var info struct {
		Release string `json:"release"`
	}
	if err := json.Unmarshal(result, &info); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(info.Release, "resources/daemon/ao")); err != nil {
		t.Fatal(err)
	}
	stageAgain := func() error {
		return exec.Command(python, "-c", stageHarnessBundlePython, cached, root, digest, "resources/daemon/ao").Run()
	}
	if err := stageAgain(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(info.Release, "resources/daemon/ao"), []byte("changed"), 0700); err != nil {
		t.Fatal(err)
	}
	if stageAgain() == nil {
		t.Fatal("accepted changed staged executable")
	}
	if _, err := os.Lstat(filepath.Join(root, "current")); !os.IsNotExist(err) {
		t.Fatal("staging activated unverified release")
	}
	if result, err := exec.Command(python, "-c", stageHarnessBundlePython, cached, root, "wrong-checksum", "resources/daemon/ao").CombinedOutput(); err == nil {
		t.Fatalf("accepted corrupt transfer: %s", result)
	}
}

func TestHarnessBundleActivationAndFailedStagePreserveCurrent(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	root := guestTempDir(t)
	old := filepath.Join(root, "releases", "old")
	next := filepath.Join(root, "releases", "next")
	for _, dir := range []string{old, next} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(old, filepath.Join(root, "current")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if out, err := exec.Command(python, "-c", activateHarnessBundlePython, root, next).CombinedOutput(); err != nil {
		t.Fatalf("activate: %v %s", err, out)
	}
	if target, err := os.Readlink(filepath.Join(root, "current")); err != nil || target != next {
		t.Fatalf("current=%s err=%v", target, err)
	}
	if _, err := exec.Command(python, "-c", activateHarnessBundlePython, root, filepath.Join(root, "missing")).CombinedOutput(); err == nil {
		t.Fatal("accepted absent rollback target")
	}
	if target, _ := os.Readlink(filepath.Join(root, "current")); target != next {
		t.Fatal("failed activation changed current")
	}
	if out, err := exec.Command(python, "-c", activateHarnessBundlePython, root, old).CombinedOutput(); err != nil {
		t.Fatalf("restore: %v %s", err, out)
	}
}
