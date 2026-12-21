package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"asb/internal/e2e"
	guestssh "asb/internal/guest"
)

// runCore covers the e2e core suite: template+create+run.
func runCore(h *e2e.Harness) {
	// --- vm build idempotency (templates fresh; 2nd run = no rebuild) ---
	r1 := h.Run("core-build-1", "", "build")
	h.ExpectExit(r1, 0, "vm build (1st)")
	r2 := h.Run("core-build-2", "", "build")
	h.ExpectExit(r2, 0, "vm build (2nd)")
	if r2.Elapsed > 30e9 {
		h.Failf("vm build 2nd run took %s — hash gate should skip rebuilding (evidence: timing)", r2.Elapsed)
	}

	// --- the fixture create already ran (banner + step lines) ---
	// assert via a fresh state read: groups per the state schema
	st := h.StateJSON()
	var state struct {
		SchemaVersion int    `json:"schemaVersion"`
		ID            string `json:"id"`
		Status        string `json:"status"`
		VMS           struct {
			Sandbox   map[string]string `json:"sandbox"`
			Gateway   map[string]string `json:"gateway"`
			VSwitch   string            `json:"vSwitch"`
			CIDROctet int               `json:"cidrOctet"`
		} `json:"vms"`
		Config struct {
			ProfileName     string           `json:"profileName"`
			Sizing          map[string]int64 `json:"sizing"`
			ConsolePassword string           `json:"consolePassword"`
		} `json:"config"`
		WorkspaceDisk map[string]any `json:"workspaceDisk"`
		Security      map[string]any `json:"security"`
		Workspaces    []struct {
			Name     string `json:"name"`
			InVmPath string `json:"inVmPath"`
			Agent    string `json:"agent"`
		} `json:"workspaces"`
		Refresh map[string]string `json:"refresh"`
	}
	if err := json.Unmarshal(st, &state); err != nil {
		h.Failf("state.json parse: %v", err)
		return
	}
	if state.Status != "Ready" {
		h.Failf("state.status = %s, want Ready", state.Status)
	}
	if state.VMS.Sandbox["name"] == "" || state.VMS.Gateway["name"] == "" || state.VMS.CIDROctet < 2 || state.VMS.CIDROctet > 254 {
		h.Failf("vms group incomplete: %+v", state.VMS)
	}
	if !strings.HasSuffix(state.VMS.Sandbox["name"], "-"+strings.Split(state.VMS.Sandbox["name"], "-")[len(strings.Split(state.VMS.Sandbox["name"], "-"))-1]) {
		h.Failf("sandbox VM name lacks suffix: %s", state.VMS.Sandbox["name"])
	}
	if state.Config.Sizing["memoryBytes"] <= 0 || state.Config.Sizing["diskBytes"] <= 0 {
		h.Failf("config.sizing: %+v", state.Config.Sizing)
	}
	if state.Config.ConsolePassword == "" {
		h.Failf("consolePassword not set")
	}
	if state.WorkspaceDisk["path"] == nil || state.WorkspaceDisk["sizeBytes"].(float64) <= 0 {
		h.Failf("workspaceDisk: %+v", state.WorkspaceDisk)
	}
	if state.Security["caFingerprint"] == "" || state.Security["caMaterialHash"] == "" {
		h.Failf("security group: %+v", state.Security)
	}
	if len(state.Workspaces) == 0 || state.Workspaces[0].Name != "default" || state.Workspaces[0].Agent != "claude" {
		h.Failf("workspaces[0]: %+v", state.Workspaces)
	}
	if state.Refresh["templateImageHash"] == "" {
		h.Failf("refresh.templateImageHash not stamped")
	}

	// --- vm list shows it ---
	lr := h.Run("core-list", "", "list")
	h.ExpectExit(lr, 0, "vm list")
	h.ExpectOut(lr, h.FixtureID, "vm list shows fixture")

	// --- list --json shape ---
	lj := h.Run("core-list-json", "", "list", "--json")
	h.ExpectExit(lj, 0, "vm list --json")
	var listDoc struct {
		Sandboxes []struct {
			ID      string            `json:"id"`
			Status  string            `json:"status"`
			VMs     map[string]string `json:"vms"`
			Network string            `json:"network"`
		} `json:"sandboxes"`
	}
	if err := json.Unmarshal([]byte(lj.Stdout), &listDoc); err != nil {
		h.Failf("list --json parse: %v", err)
	} else {
		found := false
		for _, s := range listDoc.Sandboxes {
			if s.ID == h.FixtureID {
				found = true
				if s.Network != "nat" {
					h.Failf("list --json network = %q, want nat", s.Network)
				}
				if s.VMs["sandbox"] != "Running" {
					h.Failf("list --json vms.sandbox = %q", s.VMs["sandbox"])
				}
			}
		}
		if !found {
			h.Failf("list --json missing fixture")
		}
	}

	// --- usage exits ---
	h.ExpectExit(h.Run("core-new-noprofile", "", "new", "--agent", "claude"), 2, "new without --profile")
	h.ExpectExit(h.Run("core-new-noagent", "", "new", "--profile", "default"), 2, "new without --agent")
	h.ExpectExit(h.Run("core-new-w", "", "new", "--profile", "default", "--agent", "claude", "-w", "x"), 2, "new with -w")
	h.ExpectExit(h.Run("core-new-live", "", "new", "--profile", "default", "--agent", "claude", "--name", h.FixtureID), 1, "new on LIVE sandbox refuses")

	// --- in-guest checks: cloud-init disabled + empty instances ---
	sbxIP := h.SandboxMgmtIP()
	guest := func(body string) (int, string) {
		res := sshGuest(h, sbxIP, body)
		return res.Exit, res.Stdout
	}
	exit, out := guest("cloud-init status | head -1; ls /var/lib/cloud/instances 2>/dev/null | wc -l")
	if exit != 0 || !strings.Contains(out, "disabled") {
		h.Failf("cloud-init on clone: rc=%d out=%q (want disabled)", exit, oneLineOut(out))
	}

	// --- toolchain health (core list) ---
	_, out = guest(`bash -lc 'docker --version >/dev/null 2>&1 && echo docker-ok;
		if [ "$(uname -m)" = aarch64 ]; then
			test ! -e /etc/profile.d/asb-sql.sh && docker info >/dev/null 2>&1 && ! docker inspect sqlserver >/dev/null 2>&1 && echo sql-arm-ok;
		else
			docker image inspect mcr.microsoft.com/mssql/server:2022-latest >/dev/null 2>&1 && echo sql-image-ok;
		fi;
		claude --version >/dev/null 2>&1 && echo claude-ok;
		dotnet --version >/dev/null 2>&1 && echo dotnet-ok;
		node --version >/dev/null 2>&1 && echo node-ok;
		terraform -version >/dev/null 2>&1 && echo terraform-ok;
		gh --version >/dev/null 2>&1 && echo gh-ok;
		pnpm --version >/dev/null 2>&1 && echo pnpm-ok;
		uv --version >/dev/null 2>&1 && echo uv-ok;
		pwsh --version >/dev/null 2>&1 && echo pwsh-ok;
		csharpier --version >/dev/null 2>&1 && echo csharpier-ok;
		go version >/dev/null 2>&1 && echo go-ok;
		cargo --version >/dev/null 2>&1 && echo cargo-ok;
		rustc --version >/dev/null 2>&1 && echo rustc-ok'`)
	sqlCheck := "sql-image-ok"
	if runtime.GOOS == "darwin" {
		sqlCheck = "sql-arm-ok"
	}
	for _, mark := range []string{"docker-ok", sqlCheck, "claude-ok", "dotnet-ok", "node-ok",
		"terraform-ok", "gh-ok", "pnpm-ok", "uv-ok", "pwsh-ok", "csharpier-ok",
		"go-ok", "cargo-ok", "rustc-ok"} {
		if !strings.Contains(out, mark) {
			h.Failf("toolchain missing %s (out: %s)", mark, oneLineOut(out))
		}
	}

	// --- console password: sshd drop-in ---
	_, out = guest("sudo grep -r PasswordAuthentication /etc/ssh/sshd_config.d/99-asb-no-password-auth.conf")
	if !strings.Contains(out, "PasswordAuthentication no") {
		h.Failf("sshd drop-in missing: %q", oneLineOut(out))
	}

	// --- vm exec: echo + exit code + no-args→2 ---
	er := h.RunWithEnv("core-exec-echo", "", []string{"ASB_DEBUG="},
		"exec", h.FixtureID, "--", "sh", "-c", "echo e2e-marker-123")
	h.ExpectExit(er, 0, "vm exec echo")
	if strings.TrimSpace(er.Stdout) != "e2e-marker-123" {
		h.Failf("vm exec stdout = %q, want only the guest command output", er.Stdout)
	}
	er = h.ExecIn("exit 7")
	if er.Exit != 7 {
		h.Failf("vm exec exit propagation: got %d, want 7", er.Exit)
	}
	h.ExpectExit(h.Run("core-exec-noargs", "", "exec", h.FixtureID), 2, "vm exec no command")

	// --- vm run: agent health + launch (claude --version then run shape) ---
	// the agent run is interactive; verify via a direct in-guest health probe
	// (the core suite asserts the run path — use `vm run` with an immediate-exit arg)
	rr := h.Run("core-run-agent", "", "run", h.FixtureID, "--", "--version")
	if rr.Exit != 0 {
		h.Failf("vm run --version exit %d (stderr: %s)", rr.Exit, oneLineOut(rr.Stderr))
	}
	h.ExpectOut(rr, "claude", "vm run prints claude version")

	// run -w missing → clear error (run cannot create)
	er2 := h.Run("core-run-missing-ws", "", "run", h.FixtureID, "-w", "nope")
	if er2.Exit == 0 || !strings.Contains(er2.Stderr+er2.Stdout, "does not exist") {
		h.Failf("vm run -w missing: exit %d (want non-zero + 'does not exist')", er2.Exit)
	}

	// --- warm run gates: unchanged policy re-pushes nothing ---
	// fingerprint the secret include mtime + allowlist mtime on the gateway.
	// BOTH includes are hash-gated (secret = canonical secret hash,
	// allowlist = sha256(httpBody + NUL + dnsBody)) — pushed only when the
	// rendered body changed. Re-push-on-change is covered by the network
	// suite's allowlist edit cycle (profile edit → run → 200/403).
	gwIP := gatewayMgmtIP(h)
	gw := func(body string) (int, string) {
		res := sshGuest(h, gwIP, body)
		return res.Exit, res.Stdout
	}
	_, secretM1 := gw("sudo stat -c %Y /etc/squid/secret.conf")
	_, allowM1 := gw("sudo stat -c %Y /etc/squid/allowlist.conf")
	w1 := h.Run("core-warm-run-1", "", "run", h.FixtureID, "--", "--version")
	h.ExpectExit(w1, 0, "warm run 1")
	_, secretM2 := gw("sudo stat -c %Y /etc/squid/secret.conf")
	_, allowM2 := gw("sudo stat -c %Y /etc/squid/allowlist.conf")
	w2 := h.Run("core-warm-run-2", "", "run", h.FixtureID, "--", "--version")
	h.ExpectExit(w2, 0, "warm run 2")
	_, secretM3 := gw("sudo stat -c %Y /etc/squid/secret.conf")
	_, allowM3 := gw("sudo stat -c %Y /etc/squid/allowlist.conf")
	if secretM1 != secretM2 && secretM2 != secretM3 {
		h.Failf("secret.conf mtime changed on every run (%s→%s→%s) — hash gates should skip", secretM1, secretM2, secretM3)
	}
	if allowM1 != allowM2 || allowM2 != allowM3 {
		h.Failf("allowlist.conf mtime changed across unchanged warm runs (%s,%s,%s) — the allowlist hash gate should skip", allowM1, allowM2, allowM3)
	}

	// --- run --agent: per-run override on the claude-default workspace ---
	// an unknown agent fails EARLY (before any flow or VM work — the pair
	// is live here) naming the fixture agents
	bogus := h.Run("core-run-agent-bogus", "", "run", h.FixtureID, "--agent", "bogus")
	if bogus.Exit != 1 || !strings.Contains(bogus.Stderr+bogus.Stdout, "available:") {
		h.Failf("run --agent bogus: exit %d, want 1 + 'available:' error (stderr: %s)", bogus.Exit, oneLineOut(bogus.Stderr))
	}
	// first codex run provisions in-guest (config seed + npm install through
	// the allowlisted registry — may take minutes; the harness sets no
	// per-run timeout) + health + headless launch
	cx1 := h.Run("core-run-agent-codex-1", "", "run", h.FixtureID, "--agent", "codex", "--", "--version")
	if cx1.Exit != 0 {
		h.Failf("run --agent codex -- --version exit %d (stderr: %s)", cx1.Exit, oneLineOut(cx1.Stderr))
	}
	h.ExpectOut(cx1, "codex", "codex run launches the effective agent")
	// repeat: seed+install stamps skip provisioning — the generous bound is
	// evidence, not a gate on a slow host (a stamp miss re-rides npm: minutes)
	cx2 := h.Run("core-run-agent-codex-2", "", "run", h.FixtureID, "--agent", "codex", "--", "--version")
	h.ExpectExit(cx2, 0, "codex run (2nd, fast path)")
	if cx2.Elapsed > 90e9 {
		h.Failf("codex run 2nd took %s — seed+install stamps should skip provisioning (evidence: timing)", cx2.Elapsed)
	}
	// plain run returns to the workspace default; claude's stamps were
	// untouched by the codex runs (per-agent stamp isolation)
	back := h.Run("core-run-agent-back-claude", "", "run", h.FixtureID, "--", "--version")
	if back.Exit != 0 {
		h.Failf("plain run after codex exit %d (stderr: %s)", back.Exit, oneLineOut(back.Stderr))
	}
	h.ExpectOut(back, "claude", "plain run returns to claude")
	// the workspace's AGENT column carries the provisioned override
	wla := h.Run("core-ws-list-agents", "", "workspace", "list", h.FixtureID)
	h.ExpectExit(wla, 0, "workspace list (agent set)")
	h.ExpectOut(wla, "(also: codex)", "workspace list shows codex in the agent set")

	// --- vm ssh: block print + --write idempotent ---
	sr := h.Run("core-ssh-print", "", "ssh", h.FixtureID)
	h.ExpectExit(sr, 0, "vm ssh print")
	// the block/one-liner dial the RESOLVED mgmt IP (the Default-Switch DNS
	// proxy is unreliable and libvirt registers no name at all). Assert the
	// alias + user lines (provider-neutral block shape) and the one-liner
	// against the IP the harness resolves through the same provider-snapshot
	// contract; the name fallback only renders when no IP is reported yet.
	h.ExpectOut(sr, "Host asb-asb-sbx-", "vm ssh block alias")
	h.ExpectOut(sr, "User agent", "vm ssh block user")
	if ip := h.SandboxMgmtIP(); ip != "" {
		host, port := guestssh.SSHHostPort(ip)
		if port != 22 {
			h.ExpectOut(sr, "    Port "+strconv.Itoa(port), "vm ssh port")
		}
		h.ExpectOut(sr, "    HostName "+host, "vm ssh block HostName")
		h.ExpectOut(sr, "agent@"+host, "vm ssh one-liner")
	} else {
		h.ExpectOut(sr, "    HostName asb-sbx-", "vm ssh block HostName (name fallback)")
		h.ExpectOut(sr, "agent@asb-sbx-", "vm ssh one-liner (name fallback)")
	}
	h.Run("core-ssh-write", "", "ssh", h.FixtureID, "--write")
	before := sshConfigCount()
	h.Run("core-ssh-write-2", "", "ssh", h.FixtureID, "--write")
	if sshConfigCount() != before {
		h.Failf("vm ssh --write not idempotent (blocks: %d → %d)", before, sshConfigCount())
	}

	// --- vm code: host-independent presence gate (exec.LookPath) ---
	// MISSING: PATH scrubbed of every code-bearing entry → exit 1 + the
	// not-found message, regardless of the operator's own VS Code install
	// (per-user installs live on PATH; a hardcoded os.Stat check only
	// passes this test on hosts WITHOUT such an install). pwsh/ssh entries
	// carry no code executable and survive the scrub, so the provider probe
	// (which gates this verb) still succeeds.
	noCode := pathWithoutCode()
	mc := h.RunWithEnv("core-code-missing", "", []string{"PATH=" + noCode}, "code", h.FixtureID)
	if mc.Exit != 1 || !strings.Contains(mc.Stderr, "not found on PATH") {
		h.Failf("vm code without code CLI: exit %d (stderr: %s)", mc.Exit, oneLineOut(mc.Stderr))
	}
	// PRESENT: a stub code executable prepended to PATH is found + launched,
	// and its exit code propagates. Shape per
	// host OS: windows launches code.cmd (a batch file); unix has no
	// extension fallback in exec.LookPath, so the stub is a +x script named
	// exactly `code`.
	stubDir, err := os.MkdirTemp("", "asb-e2e-code-stub-*")
	if err != nil {
		h.Failf("code stub dir: %v", err)
	}
	stubName, stubBody := "code", "#!/bin/sh\nexit 0\n"
	if runtime.GOOS == "windows" {
		stubName, stubBody = "code.cmd", "@rem asb e2e code stub\r\n@exit 0\r\n"
	}
	if err := os.WriteFile(filepath.Join(stubDir, stubName), []byte(stubBody), 0o755); err != nil {
		h.Failf("code stub write: %v", err)
	}
	pc := h.RunWithEnv("core-code-stub", "", []string{"PATH=" + stubDir + string(os.PathListSeparator) + os.Getenv("PATH")}, "code", h.FixtureID)
	if pc.Exit != 0 {
		h.Failf("vm code with stub CLI: exit %d (stderr: %s)", pc.Exit, oneLineOut(pc.Stderr))
	}

	// --- vm resize: running→refuse; stopped→apply ---
	rrz := h.Run("core-resize-running", "", "resize", h.FixtureID, "--workspace-disk", "60G")
	if rrz.Exit == 0 {
		h.Failf("resize while running must fail (exit 0)")
	}
	h.ExpectExit(h.Run("core-resize-stop", "", "stop", h.FixtureID), 0, "stop for resize")
	h.ExpectExit(h.Run("core-resize-apply", "", "resize", h.FixtureID, "--workspace-disk", "60G"), 0, "resize --workspace-disk")
	h.ExpectExit(h.Run("core-resize-start", "", "start", h.FixtureID), 0, "start after resize")

	// --- delete→new recreate (state survives; fresh suffix; /data survives) ---
	markerRes := sshGuestRetryRe(h, h.SandboxMgmtIP, "echo e2e-data-marker-$$ > /data/workspace/default/e2e-marker.txt; cat /data/workspace/default/e2e-marker.txt")
	marker := markerRes.Stdout
	if !strings.Contains(marker, "e2e-data-marker") {
		h.Failf("marker write on /data failed: %q", oneLineOut(marker))
	}
	suffixBefore := vmSuffix(h)
	h.ExpectExit(h.Run("core-delete", "", "delete", h.FixtureID, "--force"), 0, "delete (preserve)")
	h.ExpectExit(h.Run("core-new-recreate", "", "new", "--profile", "default", "--agent", "claude", "--name", h.FixtureID, "--memory", "2G"), 0, "new (adopt)")
	suffixAfter := vmSuffix(h)
	if suffixBefore == "" || suffixBefore == suffixAfter {
		h.Failf("recreate must use a FRESH suffix (%q → %q)", suffixBefore, suffixAfter)
	}
	// the recreate produced a NEW pair with a NEW mgmt lease — re-resolve
	sbxIP = h.SandboxMgmtIP()
	marker2 := sshGuestRetryRe(h, h.SandboxMgmtIP, "cat /data/workspace/default/e2e-marker.txt 2>/dev/null").Stdout
	if !strings.Contains(marker2, "e2e-data-marker") {
		h.Failf("/data marker did not survive recreate: %q", oneLineOut(marker2))
	}
	h.ExpectExit(h.Run("core-status-after-recreate", "", "status", h.FixtureID), 0, "status after recreate")

	// --- throwaway: delete --forget vs default + --delete-disk. Chained
	// (-suite=all) mode uses a THROWAWAY id: the fixture must survive for
	// the later suites (the old form forgot the shared fixture mid-chain).
	tw := h.FixtureID
	if h.Chained {
		tw = h.FixtureID + "-tw"
	}
	h.ExpectExit(h.Run("core-delete-forget", "", "delete", tw, "--force", "--forget"), 0, "delete --forget")
	if _, err := os.Stat(filepath.Join(h.Root, "sandboxes", tw, "state.json")); !os.IsNotExist(err) {
		h.Failf("--forget must remove state.json")
	}
	if _, err := os.Stat(filepath.Join(h.Root, "ca", tw)); !os.IsNotExist(err) {
		h.Failf("--forget must remove the CA dir")
	}
	h.ExpectExit(h.Run("core-new-throwaway", "", "new", "--profile", "default", "--agent", "claude", "--name", tw, "--memory", "2G"), 0, "throwaway create")
	h.ExpectExit(h.Run("core-delete-disk", "", "delete", tw, "--force", "--delete-disk"), 0, "delete --delete-disk")
	if _, err := os.Stat(h.DiskJoin("workspaces", tw+".vhdx")); !os.IsNotExist(err) {
		h.Failf("--delete-disk must remove the workspace VHDX")
	}
}

// sshGuest runs one captured SSH exec against a guest IP (PATH ssh; the
// harness talks directly — vm exec rides the default workspace).
func sshGuest(h *e2e.Harness, ip, body string) e2e.RunResult {
	key := filepath.Join(h.Root, "ssh", "id_ed25519")
	host, port := guestssh.SSHHostPort(ip)
	cmd := exec.Command("ssh", "-p", strconv.Itoa(port), "-i", key,
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile="+knownHostsFile(),
		"-o", "ConnectTimeout=20",
		"agent@"+host, "bash -c '"+strings.ReplaceAll(body, "'", `'\''`)+"'")
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	res := e2e.RunResult{Stdout: out.String()}
	if ee, ok := err.(*exec.ExitError); ok {
		res.Exit = ee.ExitCode()
	} else if err != nil {
		res.Exit = -1
		res.Stderr = err.Error()
	}
	return res
}

// gatewayMgmtIP resolves the gateway's mgmt IPv4 (provider-routed via the
// harness: the resolver filters the mgmt adapter by contract —
// an unfiltered adapter[0] grab can take the wrong NIC).
func gatewayMgmtIP(h *e2e.Harness) string {
	return h.GatewayMgmtIP()
}

// vmSuffix returns the current VM-name suffix from state.
func vmSuffix(h *e2e.Harness) string {
	raw := h.StateJSON()
	var s struct {
		VMS struct {
			Sandbox struct {
				Name string `json:"name"`
			} `json:"sandbox"`
		} `json:"vms"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	parts := strings.Split(s.VMS.Sandbox.Name, "-")
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-1]
}

// sshConfigCount counts asb marker blocks in ~/.ssh/config.
func sshConfigCount() int {
	home, _ := os.UserHomeDir()
	raw, err := os.ReadFile(filepath.Join(home, ".ssh", "config"))
	if err != nil {
		return 0
	}
	return strings.Count(string(raw), "# Generated by asb")
}

// sshGuestRetry dials the guest with retries (the lifecycle suite's clock
// pattern): after a VM start/stop/recreate the SSH listener needs a few
// seconds — a single dial races the listener (harness race, not product).
// reIP re-resolves the mgmt IP each attempt (a stop/start cycle may renew
// the DHCP lease; the pre-resolved address goes stale).
func sshGuestRetry(h *e2e.Harness, ip string, body string) e2e.RunResult {
	return sshGuestRetryRe(h, func() string { return ip }, body)
}

func sshGuestRetryRe(h *e2e.Harness, reIP func() string, body string) e2e.RunResult {
	var res e2e.RunResult
	for attempt := 0; attempt < 24; attempt++ {
		ip := reIP()
		res = sshGuest(h, ip, body)
		out := res.Stdout + res.Stderr
		if res.Exit == 0 && !strings.Contains(out, "Connection timed out") &&
			!strings.Contains(out, "Permission denied") &&
			!strings.Contains(out, "Connection refused") {
			return res
		}
		if attempt < 23 {
			time.Sleep(5 * time.Second)
		}
	}
	return res
}

// pathWithoutCode returns PATH with every entry that carries a `code`
// executable removed — the `vm code` not-found branch must not depend on the
// operator's own VS Code install (the verb checks via exec.LookPath;
// per-user installs live on PATH). The list separator is the host OS's.
func pathWithoutCode() string {
	var kept []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dirHasCodeExecutable(dir) {
			continue
		}
		kept = append(kept, dir)
	}
	return strings.Join(kept, string(os.PathListSeparator))
}

// dirHasCodeExecutable reports whether dir carries a `code` executable —
// windows resolves code.com/.exe/.cmd/.bat (PATHEXT); unix only an
// exactly-named `code`.
func dirHasCodeExecutable(dir string) bool {
	names := []string{"code"}
	if runtime.GOOS == "windows" {
		names = []string{"code.com", "code.exe", "code.cmd", "code.bat"}
	}
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}
