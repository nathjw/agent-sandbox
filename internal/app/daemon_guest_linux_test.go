package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Exercise the actual guest script against a disposable primary listener
// and a stub systemctl. No ASB installation, SSH or systemd is involved.
func TestDaemonGuestProtocol(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var msg hostMessage
		if r.Method != "POST" || r.URL.Path != "/internal/daemon-update" || r.Header.Get("Origin") != "" || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&msg) != nil || msg.HostID != "host" {
			t.Error("unexpected control request")
		}
		if msg.Action == "claim" {
			w.WriteHeader(409)
			return
		}
		fmt.Fprint(w, `{"mode":"asb","hostId":"host","installedTag":"v1.0.0","phase":"idle"}`)
	}))
	defer server.Close()
	write("systemctl", fmt.Sprintf("#!/bin/sh\necho %d\n", os.Getpid()))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("HTTP_PROXY", "http://invalid.invalid")
	for _, name := range []string{"mobile", "current/resources/daemon"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if err := os.Symlink(exe, filepath.Join(dir, "current/resources/daemon/ao")); err != nil {
		t.Fatal(err)
	}
	write("mobile/identity.json", `{"hostId":"host"}`)
	write("running.json", fmt.Sprintf(`{"pid":%d,"port":%s}`, os.Getpid(), strings.TrimPrefix(server.URL, "http://127.0.0.1:")))
	run := func(action, hash string, want int) {
		t.Helper()
		msg, _ := json.Marshal(hostMessage{HostID: "host", Action: action})
		cmd := exec.Command(python, "-I", "-c", daemonProtocolPython, dir, filepath.Join(dir, "running.json"), daemonUnit, dir, exe, hash, string(msg))
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState.ExitCode() != want {
			t.Fatal(action, string(out), cmd.ProcessState)
		}
		if want == 0 {
			var reply daemonStatus
			if json.Unmarshal(out, &reply) != nil || reply.InstalledTag != "v1.0.0" {
				t.Fatal(string(out))
			}
		}
	}
	run("poll", digest, 0)
	run("claim", digest, 9)
	run("claim", "bad", 4)
	write("mobile/identity.json", `{"hostId":"other"}`)
	run("poll", digest, 2)
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}
