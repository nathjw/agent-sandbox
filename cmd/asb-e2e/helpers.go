package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"asb/internal/e2e"
	"asb/internal/guest"
)

// ---- host sink (probe injected headers without external services) ----

var (
	sinkHits   atomic.Int64
	sinkHeader atomic.Pointer[string]
	sinkServer *http.Server
)

// startSink starts a host net/http listener on 127.0.0.1:0 and returns
// "host:port" (the fixture profile's ports.json entry rides this).
func startSink() string {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "header-probe") {
			h := r.Header.Get("Authorization")
			sinkHeader.Store(&h)
		}
		sinkHits.Add(1)
		w.WriteHeader(200)
		_, _ = w.Write([]byte("ok"))
	})
	// the gateway hops to the HOST vNIC address (192.168.64.1) — the
	// sink must listen on ALL interfaces (loopback-only is unreachable)
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		return ""
	}
	sinkServer = &http.Server{Handler: mux}
	go func() { _ = sinkServer.Serve(ln) }()
	return ln.Addr().String()
}

func stopSink() {
	if sinkServer != nil {
		_ = sinkServer.Close()
		sinkServer = nil
	}
}

func portOf(hostPort string) int {
	_, port, _ := net.SplitHostPort(hostPort)
	n := 0
	for _, c := range port {
		n = n*10 + int(c-'0')
	}
	return n
}

// ---- gateway log streaming (vm gateway logs via the ssh CLI) ----

// knownHostsFile is the ssh(1) UserKnownHostsFile target — the host OS's
// null device (the probes dial fixture IPs with StrictHostKeyChecking=no;
// nothing may be persisted): NUL on windows, /dev/null elsewhere (a literal
// "NUL" file on unix would accumulate and poison cross-run entries).
func knownHostsFile() string {
	if runtime.GOOS == "windows" {
		return "NUL"
	}
	return "/dev/null"
}

var logStreamCmd *exec.Cmd

// startGatewayLogs tails the squid access log in the background (captured to
// a harness temp file; readStream picks it up after traffic).
func startGatewayLogs(h *e2e.Harness) string {
	gwIP := gatewayMgmtIP(h)
	key := filepath.Join(h.Root, "ssh", "id_ed25519")
	out := filepath.Join(h.Root, "e2e-logs", "gateway-stream.txt")
	host, port := guest.SSHHostPort(gwIP)
	cmd := exec.Command("ssh", "-p", strconv.Itoa(port), "-i", key,
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile="+knownHostsFile(),
		"agent@"+host, "sudo tail -F -n 5 /var/log/squid/access.log")
	f, err := os.Create(out)
	if err != nil {
		h.Failf("gateway log stream open: %v", err)
		return ""
	}
	cmd.Stdout = f
	logStreamCmd = cmd
	if err := cmd.Start(); err != nil {
		h.Failf("gateway log stream start: %v", err)
		return out
	}
	return out
}

func stopGatewayLogs(path string) {
	if logStreamCmd != nil && logStreamCmd.Process != nil {
		_ = logStreamCmd.Process.Kill()
		_ = logStreamCmd.Wait()
		logStreamCmd = nil
	}
}

// readStream reads the captured stream (best-effort; short settle waits).
func readStream(h *e2e.Harness, path string) string {
	for i := 0; i < 10; i++ {
		raw, err := os.ReadFile(path)
		if err == nil && len(raw) > 0 {
			return string(raw)
		}
		time.Sleep(500 * time.Millisecond)
	}
	raw, _ := os.ReadFile(path)
	return string(raw)
}

// ---- misc ----

// runWithStdin feeds stdin to one asb invocation (secret add reads the
// value from stdin; never argv).
func runWithStdin(h *e2e.Harness, name, stdin string, args ...string) e2e.RunResult {
	return h.RunWithStdin(name, "", stdin, args...)
}

func appendFile(path, content string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(content)
}

func writeJSON(path string, v any) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err == nil {
		_ = os.WriteFile(path, append(raw, '\n'), 0o600)
	}
}

// lastNonEmptyLine returns the final non-blank line of s — the payload of an
// `asb exec` invocation (the console prepends the "Running on sandbox 'x'"
// task line on non-TTY stdout, so the raw blob never parses as a number).
func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\r\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t
		}
	}
	return ""
}

func parseI64(s string) int64 {
	n := int64(0)
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func oneLineOut(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return strings.ReplaceAll(s, "\n", " | ")
}

// mkRepo creates a host git repo with one commit + WIP (sync fixture).
func mkRepo(repo string) error {
	if err := os.MkdirAll(repo, 0o755); err != nil {
		return err
	}
	run := func(args ...string) ([]byte, error) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		return cmd.CombinedOutput()
	}
	if _, err := run("init", "-b", "main"); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("init content\n"), 0o644); err != nil {
		return err
	}
	if _, err := run("add", "."); err != nil {
		return err
	}
	if _, err := run("commit", "-m", "init"); err != nil {
		return err
	}
	// WIP: an uncommitted modification
	return os.WriteFile(filepath.Join(repo, "README.md"), []byte("init content\nwip change\n"), 0o644)
}

var (
	_ = e2e.RunResult{}
	_ = fmt.Sprintf
	_ = time.Second
)

// hostGit runs one git command in the repo (test helper).
func hostGit(repo string, args ...string) {
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	_ = cmd.Run()
}

// ---- direct-egress targets (host-side raw TCP listeners) ----

// hostLANIP returns the host's own address on a network the sandbox can reach
// directly: the first global-unicast IPv4 outside the sandbox private network
// (10.42.0.0/16) and the shared egress network (192.168.64.0/24) — the two
// ranges the directAllow loader refuses. "" = no such address (the caller
// SKIPs the direct-egress section).
func hostLANIP() string {
	_, privnet, _ := net.ParseCIDR("10.42.0.0/16")
	_, egress, _ := net.ParseCIDR("192.168.64.0/24")
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		// a DOWN interface's addresses are not in the local route table, so a
		// listener would never receive the NAT'd flow
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, aerr := iface.Addrs()
		if aerr != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
				continue
			}
			if privnet.Contains(ip) || egress.Contains(ip) {
				continue
			}
			return ip.String()
		}
	}
	return ""
}

// startTCPListener starts a raw TCP accept loop on ALL interfaces (the
// sandbox's NAT'd flow arrives on the host's LAN address, never loopback) and
// returns "host:port" plus its stop function. Accepted connections are closed
// immediately — the probes only need the handshake.
func startTCPListener() (string, func()) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		return "", func() {}
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}
