package selfupdate

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const payload = "new CLI"

func fixture(t *testing.T, version string) (updater, *atomic.Int32) {
	t.Helper()
	count := new(atomic.Int32)
	mux := http.NewServeMux()
	mux.HandleFunc("/latest/download/VERSION", func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		fmt.Fprintln(w, version)
	})
	mux.HandleFunc("/tags/v1.10.0", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":"v1.10.0","draft":false,"prerelease":false,"immutable":true,"assets":[{"name":"asb","state":"uploaded","digest":"sha256:%x"}]}`, sha256.Sum256([]byte(payload)))
	})
	mux.HandleFunc("/download/v1.10.0/asb.sha256", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%x  asb\n", sha256.Sum256([]byte(payload)))
	})
	mux.HandleFunc("/download/v1.10.0/asb", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, payload)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	root := t.TempDir()
	path := filepath.Join(root, "asb.exe")
	if err := os.WriteFile(path, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	return updater{
		current: "v1.9.0", executable: path, asset: "asb", baseURL: server.URL, apiURL: server.URL,
		prefsPath: filepath.Join(root, "prefs"), now: time.Now,
		out: io.Discard, in: strings.NewReader("1\n"),
	}, count
}

func TestChoices(t *testing.T) {
	for _, choice := range []string{"2", "", "3"} {
		t.Run("skip"+choice, func(t *testing.T) {
			u, checks := fixture(t, "v1.10.0")
			now := time.Now()
			u.now = func() time.Time { return now }
			run := func(answer string, wantPrompt bool) {
				t.Helper()
				var out strings.Builder
				u.in, u.out = strings.NewReader(answer+"\n"), &out
				if err := u.run(t.Context(), true, false); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(out.String(), "Update now") != wantPrompt {
					t.Fatalf("unexpected prompt: %q", out.String())
				}
			}
			run(choice, true)
			now = now.Add(5 * time.Hour)
			run("1", false)
			if checks.Load() != 1 {
				t.Fatal("check repeated too soon")
			}
			now = now.Add(18 * time.Hour)
			run("1", false)
			if choice == "3" {
				if checks.Load() != 2 {
					t.Fatal("skipping a version should still check for newer releases")
				}
				later, _ := fixture(t, "v1.11.0")
				u.baseURL = later.baseURL
				now = now.Add(6 * time.Hour)
				run("3", true)
			} else {
				if checks.Load() != 1 {
					t.Fatal("checked while snoozed")
				}
				now = now.Add(time.Hour)
				run("2", true)
			}
			if err := u.run(t.Context(), false, true); err != nil {
				t.Fatal(err)
			}
			assertBinary(t, u.executable, "old")
		})
	}
}

func assertBinary(t *testing.T, path, want string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Fatalf("unexpected binary at %s (err=%v)", path, err)
	}
}

func TestExplicitUpgradeOverridesSkip(t *testing.T) {
	u, _ := fixture(t, "v1.10.0")
	u.in = strings.NewReader("3\n")
	if err := u.run(t.Context(), true, false); err != nil {
		t.Fatal(err)
	}
	if err := u.run(t.Context(), false, false); err != nil {
		t.Fatal(err)
	}
	assertBinary(t, u.executable, payload)
}

func TestInvalidOrOlderRelease(t *testing.T) {
	for _, tag := range []string{"v1.9.0", "v1.7.1", "v2.0.0-rc.1", "v2.0", "v1.10.0+build", "../v2.0.0"} {
		u, _ := fixture(t, tag)
		var out strings.Builder
		u.out = &out
		if err := u.run(t.Context(), true, false); err != nil || out.Len() != 0 {
			t.Fatalf("unexpected automatic check %q: %v %s", tag, err, &out)
		}
		assertBinary(t, u.executable, "old")
	}
}

func TestCheckFailureIsThrottled(t *testing.T) {
	u, checks := fixture(t, "invalid")
	for range 2 {
		if err := u.run(t.Context(), true, false); err != nil {
			t.Fatal(err)
		}
	}
	if checks.Load() != 1 {
		t.Fatal("repeated a failed check")
	}
	if err := u.run(t.Context(), false, true); err == nil {
		t.Fatal("manual check ignored invalid tag")
	}
}

func TestRequiresImmutableReleaseDigest(t *testing.T) {
	for _, immutable := range []bool{false, true} {
		u, _ := fixture(t, "v1.10.0")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"tag_name":"v1.10.0","draft":false,"prerelease":false,"immutable":%t,"assets":[{"name":"asb","state":"uploaded","digest":"sha256:wrong"}]}`, immutable)
		}))
		defer server.Close()
		u.apiURL = server.URL
		if err := u.install(t.Context(), "v1.10.0"); err == nil {
			t.Fatal("accepted unverified CLI")
		}
		assertBinary(t, u.executable, "old")
	}
}

func TestCorruptDownload(t *testing.T) {
	u, _ := fixture(t, "v1.10.0")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			fmt.Fprintf(w, "%x  asb\n", sha256.Sum256([]byte(payload)))
		} else {
			io.WriteString(w, "truncated")
		}
	}))
	defer server.Close()
	u.baseURL = server.URL
	if err := u.install(t.Context(), "v1.10.0"); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("unexpected error %v", err)
	}
	assertBinary(t, u.executable, "old")
	entries, err := os.ReadDir(filepath.Dir(u.executable))
	if err != nil || len(entries) != 1 {
		t.Fatal("staging file left behind")
	}
}

// Exercise the OS rules for replacing a running image on both CI hosts.
func TestUpdateNowRunningImage(t *testing.T) {
	u, _ := fixture(t, "v1.10.0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if copyPath := os.Getenv("ASB_TEST_UPGRADE_COPY"); copyPath != "" {
		if !strings.EqualFold(copyPath, exe) {
			t.Fatalf("expected to run %s, got %s", copyPath, exe)
		}
		u.executable = exe
		if err := u.run(t.Context(), true, false); err != nil {
			t.Fatal(err)
		}
		assertBinary(t, exe, payload)
		// The original copy stays mapped through a second upgrade.
		stage := exe + ".second"
		if err := os.WriteFile(stage, []byte("second CLI"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := replaceWindows(exe, stage); err != nil {
			t.Fatal(err)
		}
		return
	}
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.executable, image, 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(u.executable, "-test.run=^TestUpdateNowRunningImage$")
	cmd.Env = append(os.Environ(), "ASB_TEST_UPGRADE_COPY="+u.executable)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	assertBinary(t, u.executable, "second CLI")
	removePreviousImages(u.executable)
	entries, err := os.ReadDir(filepath.Dir(u.executable))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected only the installed CLI after exit, got %v (%v)", entries, err)
	}
}

// Simulate an occupied backup name even on hosts where running files can be overwritten.
func TestWindowsSwapWithOccupiedBackup(t *testing.T) {
	dir := t.TempDir()
	exe, stage := filepath.Join(dir, "asb.exe"), filepath.Join(dir, "stage")
	if err := os.Mkdir(exe+".asb-previous", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stage, []byte("new"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := replaceWindows(exe, stage); err != nil {
		t.Fatal(err)
	}
	assertBinary(t, exe, "new")
	if err := replaceWindows(exe, stage); err == nil {
		t.Fatal("expected failure when the staged image is missing")
	}
	assertBinary(t, exe, "new")
}
