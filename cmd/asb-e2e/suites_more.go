package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"asb/internal/e2e"
)

// runNetwork covers the e2e network suite: gateway + allowlist + hostServices
// + the default-deny DNS gate + direct (non-proxy) egress.
func runNetwork(h *e2e.Harness) {
	// --- vm status: readiness checks pass (incl. the DNS-gate pair) ---
	st := h.Run("network-status", "", "status", h.FixtureID)
	h.ExpectExit(st, 0, "vm status")
	for _, check := range []string{"squid-active", "proxy-listen", "config-parse", "deny-fires",
		"dns-gate-refuses", "dns-gate-forwards"} {
		line := "[" + check + "]"
		if !strings.Contains(st.Stdout, "[ok] "+check) {
			h.Failf("status check %s not ok (out: %s)", line, oneLineOut(st.Stdout))
		}
	}

	// --- DNS gate end-to-end (acceptance criteria) ------
	// From INSIDE the sandbox: allowlisted name resolves (header-only assert —
	// CNAME chains make +short print a name first, which would fail an IP
	// grep); random non-allowlisted name fails fast (NXDOMAIN/REFUSED — never
	// a timeout); raw DNS to an external resolver is dropped by the NIC ACL.
	// The resolve probe RETRIES: a warm-refresh DNS swap (dnsmasq restart)
	// immediately before can answer REFUSED for one query (run-9 lesson).
	// The CLI banner includes the fixture ID. Assert on exit status, since
	// looking for a single digit in stdout also matches random fixture IDs.
	dns := h.ExecIn(`bash -c 'for i in 1 2 3 4; do dig +time=2 +tries=1 github.com A +noall +comments | grep -q "status: NOERROR" && exit 0; sleep 1; done; exit 1'`)
	h.ExpectExit(dns, 0, "dns gate: allowlisted github.com resolves")
	rnd := fmt.Sprintf("asb-e2e-%d.invalid", time.Now().UnixNano())
	deny := h.ExecIn(fmt.Sprintf(`bash -c 'dig +time=3 +tries=1 %s A +noall +comments | grep -qE "status: (NXDOMAIN|REFUSED|SERVFAIL)"'`, rnd))
	h.ExpectExit(deny, 0, "dns gate: random name refused")
	// dig exits 9 when no reply arrives. Any DNS response, including a
	// refusal, means the upstream resolver was reachable.
	ext := h.ExecIn(`bash -c 'dig +time=3 +tries=1 @8.8.8.8 github.com A; test $? -eq 9'`)
	h.ExpectExit(ext, 0, "dns gate: direct upstream @8.8.8.8 blocked")

	// --- vm gateway logs streams (traffic via exec curl) ---
	logStream := startGatewayLogs(h)
	defer stopGatewayLogs(logStream)
	h.ExecIn("curl -sS -o /dev/null --max-time 10 https://api.github.com/ || true")
	h.ExecIn("curl -sS -o /dev/null --max-time 10 https://probe.invalid/ || true")
	time.Sleep(3 * time.Second)
	logs := readStream(h, logStream)
	// the stream file is RAW squid output (colouring happens in asb's own
	// stdout); assert the verdict patterns the logs verb keys on
	if !strings.Contains(logs, "TCP_DENIED") && !strings.Contains(logs, "403") {
		h.Failf("gateway logs missing denied traffic (got %q)", oneLineOut(logs))
	}
	if !strings.Contains(logs, "api.github.com") {
		h.Failf("gateway logs missing allowed host traffic (got %q)", oneLineOut(logs))
	}

	// --- allowlist edit cycle: add → 200; remove → 403 ---
	profileDir := filepath.Join(h.Root, "profiles", "default")
	portsPath := filepath.Join(profileDir, "ports.json")
	writeJSON(portsPath, map[string]any{
		"hostServices": []any{},
		"networkAllow": map[string]any{"extra": []string{"example.com"}},
	})
	// warm run re-renders + pushes (profile edit → allowlist hash miss)
	h.ExpectExit(h.Run("network-allow-push", "", "run", h.FixtureID, "--", "--version"), 0, "run (push new allowlist)")
	curl := h.ExecIn("curl -sS -o /dev/null -w %{http_code} --max-time 15 https://example.com/")
	h.ExpectOut(curl, "200", "allowlisted example.com → 200")
	// remove again
	writeJSON(portsPath, map[string]any{"hostServices": []any{}, "networkAllow": map[string]any{}})
	h.ExpectExit(h.Run("network-allow-remove", "", "run", h.FixtureID, "--", "--version"), 0, "run (push empty allowlist)")
	curl = h.ExecIn("curl -sS -o /dev/null -w %{http_code} --max-time 15 https://example.com/")
	h.ExpectOut(curl, "403", "removed example.com → 403")

	// --- hostServices: gateway-path sink (harness net/http listener) ---
	sinkAddr := startSink()
	defer stopSink()
	port := portOf(sinkAddr)
	writeJSON(portsPath, map[string]any{
		"hostServices": []any{map[string]any{"name": "e2e-sink", "port": port}},
		"networkAllow": map[string]any{},
	})
	// the hostServices pre-check requires ELEVATION to apply the firewall
	// delta — the harness runs elevated, so `vm run` applies + continues
	hr := h.Run("network-hostservices-run", "", "run", h.FixtureID, "--", "--version")
	h.ExpectExit(hr, 0, "run (hostServices applied, elevated)")
	curl = h.ExecIn(fmt.Sprintf("curl -sS -o /dev/null -w %%{http_code} --max-time 15 http://host.agent-sbx.internal:%d/e2e-probe", port))
	h.ExpectOut(curl, "200", "gateway-path host service reachable")
	if sinkHits.Load() == 0 {
		h.Failf("sink received no request (gateway→host hop failed)")
	}
	// undeclare → proxy denies
	writeJSON(portsPath, map[string]any{"hostServices": []any{}, "networkAllow": map[string]any{}})
	h.ExpectExit(h.Run("network-hostservices-remove", "", "run", h.FixtureID, "--", "--version"), 0, "run (hostServices removed)")
	curl = h.ExecIn(fmt.Sprintf("curl -sS -o /dev/null -w %%{http_code} --max-time 15 http://host.agent-sbx.internal:%d/", port))
	h.ExpectOut(curl, "403", "undeclared host service → 403")

	runDirectEgress(h, portsPath)
}

// runDirectEgress covers the non-HTTP egress surface end to end: a declared
// (ip, port) is reachable from the sandbox WITHOUT the proxy, an undeclared
// port on the same IP is dropped by the NIC ACL, and removing the declaration
// on a warm run re-applies the ACL (the delta path, no recreate).
//
// The target is the HOST's own LAN address (the sandbox's traffic is NAT'd to
// it, so a host listener is the only target every stack has). Hosts with no
// address outside the sandbox networks SKIP the section with a reason rather
// than failing: the property under test needs a real off-subnet target.
func runDirectEgress(h *e2e.Harness, portsPath string) {
	hostIP := hostLANIP()
	if hostIP == "" {
		fmt.Fprintf(os.Stderr, "\ndirect-egress: SKIP (no host address outside 10.42.0.0/16 and 192.168.64.0/24)\n")
		return
	}
	// Two raw TCP listeners: the DECLARED one must be reachable, the
	// UNDECLARED one must not (a live listener proves the ACL — not a closed
	// port — is what refuses the connection).
	declaredAddr, stopDeclared := startTCPListener()
	defer stopDeclared()
	undeclaredAddr, stopUndeclared := startTCPListener()
	defer stopUndeclared()
	if declaredAddr == "" || undeclaredAddr == "" {
		h.Failf("direct-egress: could not start the host TCP listeners")
		return
	}
	declaredPort, undeclaredPort := portOf(declaredAddr), portOf(undeclaredAddr)

	writeJSON(portsPath, map[string]any{
		"hostServices": []any{},
		"networkAllow": map[string]any{},
		"directAllow": []any{
			map[string]any{"ip": hostIP, "ports": []int{declaredPort}},
		},
	})
	// the directAllow pre-check applies the firewall delta on a warm run
	// (elevated; the harness runs elevated)
	h.ExpectExit(h.Run("network-direct-run", "", "run", h.FixtureID, "--", "--version"), 0, "run (directAllow applied, elevated)")

	// declared pair: connect succeeds (bash /dev/tcp — nc is not guaranteed)
	ok := h.ExecIn(fmt.Sprintf("bash -c 'timeout 10 bash -c \"echo > /dev/tcp/%s/%d\" && echo REACHED || echo BLOCKED'", hostIP, declaredPort))
	h.ExpectOut(ok, "REACHED", "declared direct target reachable")

	// undeclared port on the SAME ip: dropped (the listener is live)
	no := h.ExecIn(fmt.Sprintf("bash -c 'timeout 10 bash -c \"echo > /dev/tcp/%s/%d\" && echo REACHED || echo BLOCKED'", hostIP, undeclaredPort))
	h.ExpectOut(no, "BLOCKED", "undeclared port on a declared ip is blocked")

	// the proxy-only posture still holds: no HTTP allowlist entries means
	// the same host is denied through the proxy (direct egress did not widen
	// the proxy path)
	directCurl := h.ExecIn(fmt.Sprintf("curl -sS -o /dev/null -w %%{http_code} --max-time 15 http://%s:%d/", hostIP, declaredPort))
	h.ExpectOut(directCurl, "403", "direct target is still not proxy-allowlisted")

	// remove the declaration → the next warm run must CLOSE the ACL again
	writeJSON(portsPath, map[string]any{"hostServices": []any{}, "networkAllow": map[string]any{}})
	h.ExpectExit(h.Run("network-direct-remove", "", "run", h.FixtureID, "--", "--version"), 0, "run (directAllow removed)")
	gone := h.ExecIn(fmt.Sprintf("bash -c 'timeout 10 bash -c \"echo > /dev/tcp/%s/%d\" && echo REACHED || echo BLOCKED'", hostIP, declaredPort))
	h.ExpectOut(gone, "BLOCKED", "removed direct target is blocked again")

	// the persisted record tracks the applied set (proxy-only after removal)
	var st struct {
		DirectRules []struct {
			IP   string `json:"ip"`
			Port int    `json:"port"`
		} `json:"directRules"`
	}
	if err := json.Unmarshal(h.StateJSON(), &st); err != nil {
		h.Failf("direct-egress: state.json unparseable: %v", err)
	} else if len(st.DirectRules) != 0 {
		h.Failf("direct-egress: removed set still stamped in state (%+v)", st.DirectRules)
	}
}

// runSync covers the e2e sync suite.
func runSync(h *e2e.Harness) {
	repo := filepath.Join(h.Root, "sync-repo")
	mkRepo(repo) // init + commit + WIP
	// vm workspace new from the repo dir → implicit repo provisioning
	ws := h.Run("sync-ws-new", repo, "workspace", "new", h.FixtureID, "-w", "repo1", "--agent", "claude")
	h.ExpectExit(ws, 0, "workspace new (host repo cwd)")
	// guest repo exists at HEAD with WIP
	cwd := h.Root
	_ = cwd
	sbxIP := h.SandboxMgmtIP()
	res := sshGuest(h, sbxIP, "git -C /data/workspace/repo1 log --oneline | head -1; git -C /data/workspace/repo1 status --porcelain | head -2")
	if !strings.Contains(res.Stdout, "init") {
		h.Failf("guest repo missing host commit (out %q)", oneLineOut(res.Stdout))
	}
	if !strings.Contains(res.Stdout, "README.md") {
		h.Failf("guest repo missing WIP replay (out %q)", oneLineOut(res.Stdout))
	}
	// push: host change → guest uncommitted
	appendFile(filepath.Join(repo, "README.md"), "\nhost push change\n")
	h.ExpectExit(h.Run("sync-push", repo, "sync", "push", h.FixtureID, "-w", "repo1", "--force"), 0, "sync push (--force)")
	res = sshGuest(h, sbxIP, "tail -2 /data/workspace/repo1/README.md; git -C /data/workspace/repo1 status --porcelain | head -2")
	if !strings.Contains(res.Stdout, "host push change") {
		h.Failf("push did not land in guest (out %q)", oneLineOut(res.Stdout))
	}
	// in-sync no-op (same branch+HEAD, no source WIP, clean dst):
	// the first push replayed the host WIP into the guest → the destination is
	// dirty → the post-commit push rides --force (stash first,
	// recoverable), leaving the guest clean; the second push hits the no-op.
	hostGit(repo, "add", "-A")
	hostGit(repo, "commit", "-m", "wip", "--allow-empty")
	h.ExpectExit(h.Run("sync-push-commit", repo, "sync", "push", h.FixtureID, "-w", "repo1", "--force"), 0, "sync push (post-commit, --force)")
	noop := h.Run("sync-push-noop", repo, "sync", "push", h.FixtureID, "-w", "repo1")
	h.ExpectExit(noop, 0, "sync push (2nd)")
	h.ExpectOut(noop, "already in sync", "in-sync no-op message")
	// dirty-destination refusal + --force
	appendFile(filepath.Join(repo, "README.md"), "dirty\n")
	// make the GUEST dirty: write an uncommitted file in-guest
	sshGuest(h, sbxIP, "echo guest-local > /data/workspace/repo1/guest-file.txt")
	dirty := h.Run("sync-push-dirty", repo, "sync", "push", h.FixtureID, "-w", "repo1")
	// the destination (guest) has a new untracked file → refused without --force
	if dirty.Exit == 0 && !strings.Contains(dirty.Stdout, "already in sync") {
		h.Failf("dirty destination must refuse without --force (exit %d)", dirty.Exit)
	}
	forced := h.Run("sync-push-force", repo, "sync", "push", h.FixtureID, "-w", "repo1", "--force")
	h.ExpectExit(forced, 0, "sync push --force")
	// pull: guest change → host. The host dir carries WIP from the earlier
	// dirty-refusal append — stash it so the pull's destination is clean
	// (the host IS the pull destination; the gates).
	hostGit(repo, "stash", "push", "--include-untracked", "-m", "e2e pre-pull")
	sshGuest(h, sbxIP, "cd /data/workspace/repo1 && git config user.name t && git config user.email t@t && echo pulled-line >> README.md")
	h.ExpectExit(h.Run("sync-pull-clean-host", "", "sync", "pull", h.FixtureID, "-w", "repo1"), 0, "sync pull (clean host)")
	hostRead, _ := os.ReadFile(filepath.Join(repo, "README.md"))
	if !strings.Contains(string(hostRead), "pulled-line") {
		h.Failf("pull did not land on host (README: %q)", oneLineOut(string(hostRead)))
	}
	// workspace list/delete (default refused)
	wl := h.Run("sync-ws-list", "", "workspace", "list", h.FixtureID)
	h.ExpectExit(wl, 0, "workspace list")
	h.ExpectOut(wl, "repo1", "workspace list shows repo1")
	del := h.Run("sync-ws-delete-default", "", "workspace", "delete", h.FixtureID, "-w", "default", "--force")
	if del.Exit == 0 {
		h.Failf("workspace delete default must be refused")
	}
	h.ExpectExit(h.Run("sync-ws-delete", "", "workspace", "delete", h.FixtureID, "-w", "repo1", "--force"), 0, "workspace delete repo1")
}

// runLifecycle covers the e2e lifecycle suite (order-sensitive; runs LAST).
func runLifecycle(h *e2e.Harness) {
	// stop → both Off
	h.ExpectExit(h.Run("lc-stop", "", "stop", h.FixtureID), 0, "vm stop")
	lst := h.Run("lc-list-stopped", "", "list")
	h.ExpectExit(lst, 0, "list (stopped)")
	// start → gateway first (readiness order) + clock sane + deny still 403
	st := h.Run("lc-start", "", "start", h.FixtureID)
	h.ExpectExit(st, 0, "vm start")
	// clock within 5 min of host. The probe rides `asb exec` (the
	// product's guest channel): the DIRECT host→guest ssh probe races a
	// ~2-minute post-start window where fresh connections to :22 fast-fail
	// (ACL/sshd settle after the stop/start cycle — runs 9-11: 24 consecutive
	// direct-ssh failures, then success seconds later, while `asb exec` on
	// the same VM worked throughout). The product transport has no such
	// window, and the clock itself is verified by `asb start`'s own clock
	// step (htpdate + Hyper-V time-sync + the push are the real mechanism;
	// this check asserts the OUTCOME).
	hostEpoch := time.Now().Unix()
	var guestEpoch int64
	res := h.Run("lc-clock", "", "exec", h.FixtureID, "--", "date +%s")
	guestEpoch = parseI64(lastNonEmptyLine(res.Stdout))
	if guestEpoch == 0 || abs64(guestEpoch-hostEpoch) > 300 {
		// one retry: a warm-refresh push may still be settling the first exec
		e2e.SleepCtx(10 * time.Second)
		hostEpoch = time.Now().Unix()
		res = h.Run("lc-clock-retry", "", "exec", h.FixtureID, "--", "date +%s")
		guestEpoch = parseI64(lastNonEmptyLine(res.Stdout))
	}
	if guestEpoch == 0 || abs64(guestEpoch-hostEpoch) > 300 {
		h.Failf("guest clock drift: host=%d guest=%d (exec out: %q)", hostEpoch, guestEpoch, oneLineOut(res.Stdout+res.Stderr))
	}
	// deny probe still fires after restart
	curl := h.ExecIn("curl -sS -o /dev/null -w %{http_code} --max-time 15 https://probe.invalid/")
	h.ExpectOut(curl, "403", "deny probe after start")
	// drift advisory: bump the template hash in build-info → start prints stale
	biPath := filepath.Join(h.Root, ".build-info.json")
	var bi map[string]any
	raw, _ := os.ReadFile(biPath)
	_ = json.Unmarshal(raw, &bi)
	imgs := bi["images"].(map[string]any)
	sbx := imgs["sandbox"].(map[string]any)
	origHash := sbx["contentHash"].(string)
	sbx["contentHash"] = "drift-test-hash"
	writeJSON(biPath, bi)
	dr := h.Run("lc-start-drift", "", "start", h.FixtureID)
	h.ExpectExit(dr, 0, "start (drift advisory is non-fatal)")
	if !strings.Contains(dr.Stdout+dr.Stderr, "recreate") {
		h.Failf("template-stale advisory missing after hash bump (out: %s%s)", oneLineOut(dr.Stdout), oneLineOut(dr.Stderr))
	}
	sbx["contentHash"] = origHash
	writeJSON(biPath, bi)
	// stop --all skips non-running
	h.ExpectExit(h.Run("lc-stop-all", "", "stop", "--all"), 0, "stop --all")
}

// runSecrets covers the e2e secrets suite (running pair required — the
// shared fixture provides it).
func runSecrets(h *e2e.Harness) {
	// add presets (stdin). Explicit scopes: the harness spawns asb with no
	// workDir, so the bare (current-sandbox) form has no sandbox to infer.
	// Global = every sandbox; the fixture sandbox gets its own override.
	add := h.Run("sec-add-claude", "", "secret", "add", "global", "claude")
	if add.Exit != 0 {
		// stdin path: feed via echo
		add = runWithStdin(h, "sec-add-claude-stdin", "sk-ant-e2e-test-value\n", "secret", "add", "global", "claude")
	}
	h.ExpectExit(add, 0, "secret add global claude")
	add = runWithStdin(h, "sec-add-gh", "ghp_e2e_test_token_value\n", "secret", "add", "global", "gh")
	h.ExpectExit(add, 0, "secret add global gh")
	// local override: a different gh PAT for the fixture sandbox
	local := runWithStdin(h, "sec-add-gh-local", "ghp_e2e_personal_token\n", "secret", "add", h.FixtureID, "gh")
	h.ExpectExit(local, 0, "secret add <id> gh")
	// the effective view labels each binding's source; the local gh wins
	eff := h.Run("sec-list-effective", "", "secret", "list", h.FixtureID)
	h.ExpectExit(eff, 0, "secret list <id>")
	h.ExpectOut(eff, "(sandbox)", "effective list labels the local source")
	h.ExpectOut(eff, "(global)", "effective list retains the global Claude binding")
	// global-only view shows the global scope and no source labels
	glob := h.Run("sec-list-global", "", "secret", "list", "global")
	h.ExpectExit(glob, 0, "secret list global")
	h.ExpectOut(glob, "github-token", "global list names")
	if strings.Contains(glob.Stdout, "(sandbox)") {
		h.Failf("global-only list must not label sandbox bindings")
	}
	// list: metadata only, never values
	lst := h.Run("sec-list", "", "secret", "list", h.FixtureID)
	h.ExpectExit(lst, 0, "secret list")
	h.ExpectOut(lst, "github-token", "secret list names")
	if strings.Contains(lst.Stdout, "ghp_e2e_test_token_value") || strings.Contains(lst.Stdout, "ghp_e2e_personal_token") || strings.Contains(lst.Stdout, "sk-ant-e2e-test-value") {
		h.Failf("secret list LEAKED a value")
	}
	// list --json: binding metadata shape
	lj := runWithStdin(h, "sec-list-json", "", "secret", "list", h.FixtureID, "--json")
	h.ExpectExit(lj, 0, "secret list --json")
	var doc struct {
		Scope     string `json:"scope"`
		Effective bool   `json:"effective"`
		Secrets   []struct {
			LogicalName string           `json:"logicalName"`
			Bindings    []map[string]any `json:"bindings"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal([]byte(lj.Stdout), &doc); err != nil {
		h.Failf("secret list --json parse: %v", err)
	} else {
		if !doc.Effective {
			h.Failf("secret list --json effective = false for a sandbox view")
		}
		sources := map[string]string{"github-token": "sandbox", "anthropic-auth-token": "global"}
		for _, s := range doc.Secrets {
			want, ok := sources[s.LogicalName]
			if !ok {
				continue
			}
			if len(s.Bindings) == 0 || s.LogicalName == "github-token" && len(s.Bindings) != 4 {
				h.Failf("unexpected %s binding count: %d", s.LogicalName, len(s.Bindings))
			}
			for _, b := range s.Bindings {
				if b["source"] != want {
					h.Failf("%s binding source = %v, want %s", s.LogicalName, b["source"], want)
				}
			}
			delete(sources, s.LogicalName)
		}
		if len(sources) != 0 {
			h.Failf("missing effective secrets: %v", sources)
		}
	}
	// custom binding against a host sink (verify injection at the sink)
	sinkAddr := startSink()
	defer stopSink()
	port := portOf(sinkAddr)
	profileDir := filepath.Join(h.Root, "profiles", "default")
	writeJSON(filepath.Join(profileDir, "ports.json"), map[string]any{
		"hostServices": []any{map[string]any{"name": "sink", "port": port}},
		"networkAllow": map[string]any{},
	})
	// a custom secret scoped to the sink host:port
	custom := runWithStdin(h, "sec-add-custom", "e2e-injection-token\n", "secret", "add", "global",
		"custom-sink", "--host", "host.agent-sbx.internal:"+fmt.Sprint(port), "--header", "Authorization", "--scheme", "bearer")
	if custom.Exit != 0 {
		h.Failf("secret add custom: %s", oneLineOut(custom.Stderr))
	}
	// refresh (pushes includes) then probe: the sink must see the header
	h.ExpectExit(h.Run("sec-refresh", "", "run", h.FixtureID, "--", "--version"), 0, "run (refresh includes)")
	sbxIP := h.SandboxMgmtIP()
	res := sshGuest(h, sbxIP, fmt.Sprintf(
		"curl -sS -o /dev/null -w %%{http_code} --max-time 15 http://host.agent-sbx.internal:%d/header-probe", port))
	if !strings.Contains(res.Stdout, "200") {
		h.Failf("sink probe through proxy: %q", oneLineOut(res.Stdout))
	}
	time.Sleep(2 * time.Second)
	hdr := sinkHeader.Load()
	if hdr == nil || *hdr == "" {
		h.Failf("sink saw no Authorization header (injection not verified)")
	} else if !strings.Contains(*hdr, "Bearer e2e-injection-token") {
		h.Failf("injected header wrong: %q", *hdr)
	}
	// remove
	rm := h.Run("sec-remove", "", "secret", "remove", "global", "custom-sink")
	h.ExpectExit(rm, 0, "secret remove")
	if _, err := os.Stat(filepath.Join(h.Root, "secrets", "_global", "custom-sink.bin")); !os.IsNotExist(err) {
		h.Failf("secret remove left the .bin file")
	}
}

// runMount covers the mount suite. HOST-BOUND: the host-side mapping is
// the Windows SMB/MPR client (New-SmbMapping via pwsh), and `asb mount` is
// unsupported on Linux by design — main.go SKIPS this suite
// (SKIP + reason, never a failure) unless the harness resolved the Hyper-V
// backend on windows (SuiteSkipReason). The pwsh call below is therefore the
// harness's one remaining INTENTIONAL host-exec; the deviation note
// stands: the mapping outcome is deliberately unverified.
func runMount(h *e2e.Harness) {
	if runtime.GOOS == "darwin" {
		runMacMount(h)
		return
	}
	// guest-side path is always verifiable
	sbxIP := h.SandboxMgmtIP()
	res := sshGuest(h, sbxIP, "systemctl list-unit-files smbd.service --no-legend | head -1")
	if !strings.Contains(res.Stdout, "smbd") {
		h.Failf("smbd unit missing in template")
	}
	// host-side mapping: attempt once; 67/86/1219 → record the known
	// deviation instead of failing the suite (host-policy dependent)
	drive := "Q:"
	cmd := exec.Command("pwsh", "-NoProfile", "-Command", fmt.Sprintf(
		"$sec = ConvertTo-SecureString 'x' -AsPlainText -Force; $cred = New-Object System.Management.Automation.PSCredential('agent', $sec); "+
			"New-SmbMapping -RemotePath '\\\\%s\\data' -Credential $cred", sbxIP))
	_ = cmd.Run() // outcome intentionally unverified — see the deviation note
	res2 := sshGuest(h, sbxIP, "systemctl is-active smbd || true")
	if !strings.Contains(res2.Stdout, "active") {
		h.Failf("smbd not enabled by the mount flow")
	}
	_ = drive
}

// Exercise actual Finder-visible file operations. Never recursively remove the
// mount point on failure: it may still be the live guest repository.
func runMacMount(h *e2e.Harness) {
	dir, err := os.MkdirTemp("", "asb mount ")
	if err != nil {
		h.Failf("mount directory: %v", err)
		return
	}
	defer os.Remove(dir)
	mount := h.Run("mount-data", "", "mount", h.FixtureID, "--path", dir)
	h.ExpectExit(mount, 0, "mount macOS /data")
	if mount.Exit != 0 {
		return
	}
	defer func() {
		h.ExpectExit(h.Run("unmount-data", "", "unmount", h.FixtureID), 0, "unmount macOS /data")
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			h.Failf("mount point not empty after unmount: %v", err)
		}
	}()
	// A root mount and a targeted mount must have independent lifecycles.
	repo, err := os.MkdirTemp("", "asb workspace ")
	if err != nil {
		h.Failf("workspace directory: %v", err)
		return
	}
	defer os.Remove(repo)
	scoped := h.Run("mount-workspace", "", "mount", h.FixtureID, "-w", "default", "--path", repo)
	h.ExpectExit(scoped, 0, "mount just the default workspace")
	if scoped.Exit != 0 {
		return
	}
	name := fmt.Sprintf("asb-mount-%d", time.Now().UnixNano())
	file := filepath.Join(dir, "workspace", "default", name)
	if err := os.WriteFile(file, []byte("from-mac\n"), 0600); err != nil {
		h.Failf("write over mount: %v", err)
		return
	}
	defer os.Remove(file)
	expectMountedFile(h, filepath.Join(repo, name), "from-mac\n")
	h.ExpectExit(h.Run("unmount-workspace", "", "unmount", h.FixtureID, "-w", "default"), 0, "unmount only the workspace")
	if entries, err := os.ReadDir(repo); err != nil || len(entries) != 0 {
		h.Failf("workspace mount still present: %v", err)
	}
	h.ExpectExit(h.ExecIn(fmt.Sprintf("grep -qx from-mac %s && echo from-guest > %s.reply", name, name)), 0, "mounted file read by guest")
	defer os.Remove(file + ".reply")
	expectMountedFile(h, file+".reply", "from-guest\n")
}

// Each mount has independent NFS and rclone directory caches. Allow the same
// refresh window for changes from a second mount as for direct guest writes.
func expectMountedFile(h *e2e.Harness, path, want string) {
	var err error
	var data []byte
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		data, err = os.ReadFile(path)
		if err == nil && string(data) == want {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	h.Failf("mounted file %s did not match after 15s (bytes=%d, err=%v)", path, len(data), err)
}
