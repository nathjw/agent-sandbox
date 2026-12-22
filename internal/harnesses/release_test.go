package harnesses

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestDaemonSource(t *testing.T) {
	s := ReleaseSource{Repository: "org/repo", Access: "private", Policy: "stable", Target: DaemonTarget}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []ReleaseSource{
		{"../bad", "private", DaemonTarget, "stable", ""},
		{"org/repo", "auto", DaemonTarget, "stable", ""},
		{"org/repo", "public", "client-windows-x64", "stable", ""},
		{"org/repo", "public", DaemonTarget, "exact", ""},
		{"org/repo", "public", DaemonTarget, "exact", "v1.2"},
		{"org/repo", "public", DaemonTarget, "stable", "v1.2.3"},
	} {
		if bad.Validate() == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestDaemonFeedAndAssets(t *testing.T) {
	for _, tc := range []string{"stable", "exact", "arm64", "wrong-arch", "publisher", "component", "version", "tag", "api", "channel", "target", "size", "sha256", "missing", "untrusted", "manifest", "checksum", "truncated", "oversized"} {
		t.Run(tc, func(t *testing.T) {
			source := ReleaseSource{Repository: "org/repo", Access: "public", Policy: "stable", Target: DaemonTarget}
			tag := "v2.12.0"
			id := 2
			channel := "stable"
			if tc == "exact" {
				tag = "v3.0.0-rc.1"
				source.Policy = "exact"
				source.Tag = tag
				id = 3
				channel = "prerelease"
			}
			component, feedName, arch := "daemon", "ao-daemon.json", "x64"
			if tc == "arm64" || tc == "wrong-arch" {
				source.Target = DaemonARM64Target
				component, feedName, arch = "daemon-linux-arm64", "ao-daemon-linux-arm64.json", "arm64"
			}
			stem := "ao-daemon-" + tag + "-linux-" + arch
			name := stem + ".tar.gz"
			commit := strings.Repeat("a", 40)
			schema := "ao-sqlite-" + strings.Repeat("b", 40)
			digest := fmt.Sprintf("%x", sha256.Sum256([]byte("abc")))
			target := map[string]any{"target": source.Target, "archive": name, "size": 3, "sha256": digest}
			feed := map[string]any{"formatVersion": 1, "component": component, "publisher": source.Repository, "tag": tag, "version": tag[1:], "channel": channel,
				"sourceCommit": commit, "schemaCompatibility": schema, "apiCompatibility": map[string]int{"min": 1, "max": 1}, "releaseNotes": "ok", "targets": []any{target}}
			manifest := map[string]any{"formatVersion": 1, "sourceCommit": commit, "schemaCompatibility": schema, "sourceDate": "today", "version": tag[1:], "tag": tag}
			for k, v := range target {
				manifest[k] = v
			}
			checksum := digest + "  " + name + "\n"
			switch tc {
			case "publisher", "component", "version", "tag", "channel":
				feed[tc] = "wrong"
			case "api":
				feed["apiCompatibility"] = map[string]int{"min": 2, "max": 2}
			case "wrong-arch":
				target["target"] = DaemonTarget
			case "target", "sha256":
				target[tc] = "wrong"
			case "size":
				target["size"] = 4
			case "manifest":
				manifest["schemaCompatibility"] = "different"
			case "checksum":
				checksum = digest + "  other"
			}
			encode := func(v any) string {
				data, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			assets := []string{encode(feed), encode(manifest), checksum, "abc"}
			var inventory []githubAsset
			for i, n := range []string{feedName, stem + ".manifest.json", name + ".sha256", name} {
				if tc == "missing" && i == 1 {
					continue
				}
				inventory = append(inventory, githubAsset{int64(i + 1), n, "uploaded", fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(assets[i]))), int64(len(assets[i]))})
			}
			if tc == "untrusted" {
				inventory[0].Digest = ""
			}
			if tc == "truncated" {
				assets[3] = "ab"
			}
			if tc == "oversized" {
				assets[3] = "abcd"
			}
			archiveReads := 0
			fetch := func(ctx context.Context, path string, asset bool, w io.Writer) error {
				var data string
				switch path {
				case "?per_page=100&page=1":
					data = `[{"id":1,"tag_name":"v2.9.0","draft":false,"immutable":true,"prerelease":false},{"id":2,"tag_name":"v2.12.0","draft":false,"immutable":true,"prerelease":false},{"id":3,"tag_name":"v3.0.0-rc.1","draft":false,"immutable":true,"prerelease":true},{"id":4,"tag_name":"v9.0.0","draft":true,"prerelease":false}]`
				case fmt.Sprintf("/%d/assets?per_page=100&page=1", id):
					data = encode(inventory)
				default:
					var index int
					if _, err := fmt.Sscanf(path, "/assets/%d", &index); err != nil || !asset || index < 1 || index > 4 {
						t.Fatalf("unexpected request %s", path)
					}
					if index == 4 {
						archiveReads++
					}
					data = assets[index-1]
				}
				_, err := io.WriteString(w, data)
				return err
			}
			offer, err := source.resolve(t.Context(), fetch)
			if archiveReads != 0 {
				t.Fatal("check downloaded an archive")
			}
			switch tc {
			case "stable", "exact", "arm64", "truncated", "oversized":
				if err != nil {
					t.Fatal(err)
				}
				if offer.Release.Tag != tag || offer.Release.Target != source.Target || offer.Release.SourceCommit != commit {
					t.Fatal(offer.Release)
				}
				var out bytes.Buffer
				err = offer.Download(t.Context(), &out)
				if tc == "truncated" || tc == "oversized" {
					if err == nil {
						t.Fatal("accepted wrong length")
					}
				} else if err != nil || out.String() != "abc" {
					t.Fatal(err)
				}
			default:
				if err == nil {
					t.Fatal("accepted invalid feed or sidecars")
				}
			}
		})
	}
}

type releaseTransport func(*http.Request) (*http.Response, error)

func (fn releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestAnonymousDaemonAssetsUseHTTPS(t *testing.T) {
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	t.Setenv("GH_TOKEN", "ignored")
	source := ReleaseSource{Repository: "org/repo", Access: "public", Target: DaemonTarget, Policy: "stable"}
	for _, redirect := range []bool{false, true} {
		http.DefaultTransport = releaseTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != "https://api.github.com/repos/org/repo/releases/assets/42" || req.Header.Get("Accept") != "application/octet-stream" || req.Header.Get("Authorization") != "" {
				t.Fatal("unexpected public request", req.URL)
			}
			response := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("archive")), Header: http.Header{}}
			if redirect {
				response.StatusCode = 302
				response.Header.Set("Location", "http://example.org/plaintext")
			}
			return response, nil
		})
		var out bytes.Buffer
		err := source.fetch(t.Context(), "/assets/42", true, &out)
		if redirect && err == nil || !redirect && (err != nil || out.String() != "archive") {
			t.Fatal(err, out.String())
		}
	}
}
