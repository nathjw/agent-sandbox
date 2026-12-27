//go:build ignore

// Generate the same deterministic publisher bundle on all release hosts.
package main

import (
	"archive/tar"
	"compress/gzip"
	"debug/buildinfo"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	arch := "amd64"
	if runtime.GOOS == "darwin" {
		arch = "arm64"
	}
	dir, err := os.MkdirTemp("", "asb-publisher-")
	check(err)
	defer os.RemoveAll(dir)
	rev, err := exec.Command("git", "rev-parse", "--short=12", "HEAD").Output()
	check(err)
	bin := filepath.Join(dir, "publisher")
	const tags = "ts_omit_logtail,ts_omit_netlog,ts_omit_udptransport,ts_omit_portmapper"
	cmd := exec.Command("go", "build", "-mod=readonly", "-tags", tags, "-trimpath", "-buildvcs=false", "-ldflags", "-s -w -X main.revision="+strings.TrimSpace(string(rev)), "-o", bin, ".")
	cmd.Dir = "../../experiments/ts-poc"
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	check(cmd.Run())
	// Automatic rollback is confined to the same node layout and tsnet
	// dependency. A new storage layout needs a new compatibility prefix.
	build, err := buildinfo.ReadFile(bin)
	check(err)
	var compatibility string
	for _, dep := range build.Deps {
		if dep.Path == "tailscale.com" && dep.Replace == nil && dep.Version != "" {
			compatibility = "asb-node-v1/tsnet-" + dep.Version
		}
	}
	if compatibility == "" {
		log.Fatal("missing pinned tsnet dependency")
	}
	metadata, err := json.Marshal(map[string]any{"formatVersion": 1, "compatibility": compatibility})
	check(err)
	f, err := os.Open(bin)
	check(err)
	info, err := f.Stat()
	check(err)
	out, err := os.Create(filepath.Join("payload", "publisher-"+arch+".tar.gz"))
	check(err)
	gzipper := gzip.NewWriter(out)
	w := tar.NewWriter(gzipper)
	for _, d := range []string{"resources/", "resources/bin/"} {
		check(w.WriteHeader(&tar.Header{Name: d, Typeflag: tar.TypeDir, Mode: 0755}))
	}
	check(w.WriteHeader(&tar.Header{Name: "resources/asb-bundle.json", Typeflag: tar.TypeReg, Mode: 0644, Size: int64(len(metadata))}))
	_, err = w.Write(metadata)
	check(err)
	check(w.WriteHeader(&tar.Header{Name: "resources/bin/publisher", Typeflag: tar.TypeReg, Mode: 0755, Size: info.Size()}))
	_, err = io.Copy(w, f)
	check(err)
	check(f.Close())
	check(w.Close())
	check(gzipper.Close())
	check(out.Close())
}
