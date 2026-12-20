package agents

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func writeAgent(t *testing.T, root, name, manifest string) {
	t.Helper()
	dir := filepath.Join(root, "agents", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

const validClaude = `{"name":"claude","install":"noop","run":"claude --settings {agentHome}/settings.json {args}","health":"claude --version"}`

func TestLoadAndValidate(t *testing.T) {
	root := t.TempDir()
	writeAgent(t, root, "claude", validClaude)
	m, dir, err := Load(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "claude" || m.Health != "claude --version" {
		t.Errorf("manifest: %+v", m)
	}
	if !strings.HasSuffix(dir, "claude") {
		t.Errorf("dir = %s", dir)
	}
}

func TestLoadPreservesCLIIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, manifest, declared, cli string
	}{
		{"octopus", validClaude, "claude", "claude"},
		{"claude", `{"run":"claude {args}","health":"claude --version"}`, "", "claude"},
		{"claude", `{"name":"opencode","run":"opencode {args}","health":"opencode --version"}`, "opencode", "opencode"},
	} {
		t.Run(tc.name+"-"+tc.declared, func(t *testing.T) {
			root := t.TempDir()
			writeAgent(t, root, tc.name, tc.manifest)
			m, _, err := Load(root, tc.name)
			if err != nil {
				t.Fatal(err)
			}
			if m.Name != tc.name || m.CLIName != tc.declared || !m.UsesCLI(tc.cli) || m.UsesCLI("other") {
				t.Fatalf("agent identity=%q declared CLI=%q expected CLI=%q", m.Name, m.CLIName, tc.cli)
			}
			if tc.name != tc.cli && m.UsesCLI(tc.name) {
				t.Fatal("directory name overrides the declared CLI")
			}
		})
	}
}

func TestValidateFailures(t *testing.T) {
	cases := []struct{ name, manifest, want string }{
		{"no-run", `{"name":"x","health":"h"}`, "run is required"},
		{"no-health", `{"name":"x","run":"r {agentHome} {workspace}"}`, "health is required"},
	}
	root := t.TempDir()
	for _, c := range cases {
		writeAgent(t, root, c.name, c.manifest)
		if _, _, err := Load(root, c.name); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestLoadMissingListsAvailable(t *testing.T) {
	root := t.TempDir()
	writeAgent(t, root, "claude", validClaude)
	_, _, err := Load(root, "codex")
	if err == nil || !strings.Contains(err.Error(), "available: claude") {
		t.Errorf("missing agent error: %v", err)
	}
}

func TestRenderRunTokens(t *testing.T) {
	m := &Manifest{Run: "claude --settings {agentHome}/settings.json {args}"}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	// with args (POSIX-quoted)
	got := m.RenderRun("/data/ws/agent-home", "/data/ws", []string{"-c", "it's"}, q)
	want := "claude --settings /data/ws/agent-home/settings.json '-c' 'it'\\''s'"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	// args omitted when empty
	got = m.RenderRun("/h", "/w", nil, q)
	if got != "claude --settings /h/settings.json " && got != strings.TrimRight(got, " ") {
		t.Errorf("empty args: %q", got)
	}
}

func TestSeededManifestExact(t *testing.T) {
	// Pins the EXACT content — every seeded agent's manifest must parse as an
	// agent.json and carry the pinned shapes.
	names := SeedAgentNames()
	if len(names) != 3 {
		t.Fatalf("seed set: %v", names)
	}
	for _, n := range names {
		m, ok := SeedAgent(n)
		if !ok {
			t.Fatalf("SeedAgent(%s): not seeded", n)
		}
		var parsed Manifest
		if err := json.Unmarshal([]byte(m), &parsed); err != nil {
			t.Errorf("seed %s: unparseable: %v", n, err)
			continue
		}
		if parsed.Name != n {
			t.Errorf("seed %s: name field = %q", n, parsed.Name)
		}
		if parsed.Run == "" || parsed.Health == "" || parsed.Install == "" {
			t.Errorf("seed %s: missing required shapes: %+v", n, parsed)
		}
	}
	// claude's pinned exact lines
	if !strings.Contains(SeededManifest, `"install": "claude --version >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash"`) {
		t.Errorf("install line: %s", SeededManifest)
	}
	if !strings.Contains(SeededManifest, `"run": "claude --settings {agentHome}/settings.json {args}"`) {
		t.Errorf("run line: %s", SeededManifest)
	}
	if !strings.Contains(SeededManifest, `"health": "claude --version"`) {
		t.Errorf("health line: %s", SeededManifest)
	}
	// TUI agents ride npm --prefix ~/.local (user-writable bin on PATH)
	for _, n := range []string{"codex", "opencode"} {
		m, _ := SeedAgent(n)
		if !strings.Contains(m, "npm install -g --prefix ~/.local") {
			t.Errorf("seed %s: install must be user-local npm: %s", n, m)
		}
	}
}

func TestOpencodeRunShapeIsolation(t *testing.T) {
	raw, ok := SeedAgent("opencode")
	if !ok {
		t.Fatal("opencode not seeded")
	}
	var m Manifest
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("opencode seed unparseable: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("opencode seed fails Manifest validation: %v", err)
	}
	run := m.Run
	for _, want := range []string{
		`ocst="{agentHome}/opencode-state"`, // state root on the workspace disk
		// the four XDG bases, scoped to the command
		`XDG_CONFIG_HOME="$ocst/config"`, `XDG_DATA_HOME="$ocst/data"`,
		`XDG_STATE_HOME="$ocst/state"`, `XDG_CACHE_HOME="$ocst/cache"`,
		// one dir per base, matching opencode's <base>/opencode convention
		`"$ocst/config/opencode"`, `"$ocst/data/opencode"`,
		`"$ocst/state/opencode"`, `"$ocst/cache/opencode"`,
		// pre-XDG layout migration, called for every base
		"ocmig() {", "ocmig config; ocmig data; ocmig state; ocmig cache;",
		// seeds land in the XDG config dir
		`cp -f {agentHome}/opencode.json {agentHome}/cli.json {agentHome}/AGENTS.md "$ocst/config/opencode/"`,
		`cp -rf {agentHome}/plugins/. "$ocst/config/opencode/plugins/"`,
		// per-workspace background-service port + graceful stop
		"ocport() {", "service set port", "service stop",
	} {
		if !strings.Contains(run, want) {
			t.Errorf("opencode run shape missing %q:\n%s", want, run)
		}
	}
	// THE regression guard: a shared $HOME path is what let one workspace's
	// launch re-point another workspace's running session at a different
	// state dir (and what collided on opencode's single service port).
	if strings.Contains(run, "$HOME") || strings.Contains(run, "~/.config") {
		t.Errorf("opencode run shape must not touch $HOME (shared across workspaces):\n%s", run)
	}
	if strings.Contains(run, "oclink") || strings.Contains(run, "ln -s") {
		t.Errorf("opencode run shape must not symlink shared paths:\n%s", run)
	}
	// ordering: helpers precede use, the exec precedes the stop, and the
	// stop is the LAST action (the WAL checkpoint must run after the TUI)
	helper := strings.Index(run, "ocmig() {")
	firstMig := strings.Index(run, "ocmig config")
	seeds := strings.Index(run, `cp -f {agentHome}/opencode.json`)
	exec := strings.Index(run, "ocxdg opencode {args}")
	stop := strings.Index(run, "ocxdg opencode service stop")
	if helper < 0 || firstMig < 0 || seeds < 0 || exec < 0 || stop < 0 ||
		helper > firstMig || firstMig > seeds || seeds > exec || exec > stop {
		t.Errorf("opencode run shape ordering broken (helper=%d firstMig=%d seeds=%d exec=%d stop=%d):\n%s",
			helper, firstMig, seeds, exec, stop, run)
	}
	if !strings.HasSuffix(run, "exit $rc") {
		t.Errorf("opencode run shape must end by propagating the agent's exit code, got:\n%s", run)
	}
	// the manifest must stay parseable with the helpers spliced in: the run
	// shape carries shell double quotes, JSON-escaped in the seed
	var back Manifest
	if err := json.Unmarshal([]byte(raw), &back); err != nil || back.Run != opencodeRunShape {
		t.Errorf("seeded run does not round-trip to opencodeRunShape: %v", err)
	}
}

// findBash locates a bash for the behavioral test: PATH first, then the
// standard git-bash install locations (common on Windows dev hosts, rarely
// on PATH). "" when none is present.
func findBash() string {
	if p, err := exec.LookPath("bash"); err == nil {
		return p
	}
	for _, p := range []string{
		`C:\Program Files\Git\usr\bin\bash.exe`,
		`C:\Program Files\Git\bin\bash.exe`,
		`C:\Program Files (x86)\Git\usr\bin\bash.exe`,
	} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// wslPath translates a Windows path (C:/dir/...) to its WSL mount form
// (/mnt/c/dir/...); "" when the path has no drive letter.
func wslPath(p string) string {
	vol := filepath.VolumeName(p)
	if len(vol) < 2 {
		return ""
	}
	return "/mnt/" + strings.ToLower(vol[:1]) + p[len(vol):]
}

// bashHost resolves a usable bash for the behavioral helper tests plus the
// path spelling that bash needs (WSL translates /tmp/... to /mnt/c/...).
// "" bash = skip; ok=false = skip with the probe verdict.
func bashHost(t *testing.T) (bash, flavor string, ok bool) {
	t.Helper()
	bash = findBash()
	if bash == "" {
		t.Skip("no bash on PATH or in the standard git-bash locations")
	}
	probe := `export PATH=/usr/bin:/bin:$PATH
d=$(mktemp -d) || { echo "PROBE no"; exit 0; }
mkdir -p "$d/t" && echo x > "$d/t/f"
if [ "$(cat "$d/t/f")" = x ] && command -v cksum >/dev/null 2>&1; then s=ok; else s=no; fi
rm -rf "$d"; echo "$(uname -s 2>/dev/null) $s"`
	out, err := exec.Command(bash, "-c", probe).Output()
	probeOut := strings.TrimSpace(string(out))
	if err != nil {
		t.Skipf("bash probe failed (%v): %s", err, probeOut)
	}
	fields := strings.Fields(probeOut)
	if len(fields) < 2 || fields[len(fields)-1] != "ok" {
		t.Skipf("host bash lacks the helper prerequisites (probe: %s)", probeOut)
	}
	return bash, fields[0], true
}

// bashRoot translates a t.TempDir path into the spelling the resolved bash
// flavor understands ("" = cannot).
func bashRoot(t *testing.T, flavor, root string) string {
	t.Helper()
	root = filepath.ToSlash(root)
	if runtime.GOOS != "windows" {
		return root
	}
	switch {
	case strings.Contains(flavor, "MINGW"),
		strings.Contains(flavor, "MSYS"),
		strings.Contains(flavor, "CYGWIN"):
		return root // drive-letter paths are valid MSYS paths as-is
	case strings.HasPrefix(flavor, "Linux"): // WSL bash
		if p := wslPath(root); p != "" {
			return p
		}
		t.Skipf("cannot translate temp dir for WSL bash (flavor %s)", flavor)
	}
	t.Skipf("unrecognized bash flavor: %s", flavor)
	return ""
}

// runBashScript feeds one script to bash on stdin (env vars ride OC_*).
func runBashScript(t *testing.T, bash string, env []string, script string) {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command(bash, "-s")
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(script)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("script failed: %v\nstderr:\n%s", err, stderr.String())
	}
}

// TestOpencodeMigrateBash exercises opencodeMigrateHelper verbatim under a real
// bash: the pre-XDG layout (files directly under <kind>/) must land in
// <kind>/opencode/, idempotently, without clobbering a name that already
// arrived in the new location.
func TestOpencodeMigrateBash(t *testing.T) {
	bash, flavor, _ := bashHost(t)

	// one fresh root per case: the cases assert on an EMPTY new layout, so a
	// shared root would leak the previous case's files into the next
	script := func(root string) string {
		return `export PATH=/usr/bin:/bin:$PATH
set -u
fail() { echo "FAIL[$OC_CASE]: $2" >&2; exit 1; }
root=` + strconv.Quote(root) + `
ocst="$root/state"
` + opencodeMigrateHelper + `
mkdir -p "$ocst/config/opencode" "$ocst/data/opencode" "$ocst/state/opencode" "$ocst/cache/opencode" || fail setup mkdir
case "$OC_CASE" in
migrate)
	echo cfg > "$ocst/config/opencode.json"
	echo db > "$ocst/data/opencode.db"
	echo st > "$ocst/state/model.json"
	mkdir -p "$ocst/data/log"; echo lg > "$ocst/data/log/opencode.log"
	ocmig config; ocmig data; ocmig state; ocmig cache || fail migrate helper
	[ "$(cat "$ocst/config/opencode/opencode.json")" = cfg ] || fail migrate "config file not migrated"
	[ "$(cat "$ocst/data/opencode/opencode.db")" = db ] || fail migrate "db not migrated"
	[ "$(cat "$ocst/data/opencode/log/opencode.log")" = lg ] || fail migrate "data subdir not migrated"
	[ "$(cat "$ocst/state/opencode/model.json")" = st ] || fail migrate "state file not migrated"
	[ ! -e "$ocst/config/opencode.json" ] || fail migrate "legacy config left behind"
	[ -d "$ocst/config/opencode" ] || fail migrate "new config dir gone"
	;;
repeat)
	echo cfg > "$ocst/config/opencode.json"
	ocmig config; ocmig config; ocmig config || fail repeat helper
	[ "$(cat "$ocst/config/opencode/opencode.json")" = cfg ] || fail repeat "contents lost"
	[ ! -e "$ocst/config/opencode.json" ] || fail repeat "legacy file re-appeared"
	[ "$(ls "$ocst/config/opencode/opencode.json" | wc -l)" -eq 1 ] || fail repeat "duplicate copy"
	;;
conflict)
	echo legacy > "$ocst/config/opencode.json"
	echo new > "$ocst/config/opencode/opencode.json"
	ocmig config || fail conflict helper
	[ "$(cat "$ocst/config/opencode/opencode.json")" = new ] || fail conflict "new copy clobbered"
	[ "$(cat "$ocst/config/opencode.json")" = legacy ] || fail conflict "legacy file removed on conflict"
	;;
fresh)
	echo new > "$ocst/config/opencode/opencode.json"
	ocmig config || fail fresh helper
	[ "$(cat "$ocst/config/opencode/opencode.json")" = new ] || fail fresh "fresh layout disturbed"
	[ "$(ls -A "$ocst/config" | wc -l)" -eq 1 ] || fail fresh "fresh layout gained entries"
	;;
*)
	fail setup "unknown OC_CASE: $OC_CASE"
	;;
esac`
	}

	for _, tc := range []string{"migrate", "repeat", "conflict", "fresh"} {
		t.Run(tc, func(t *testing.T) {
			runBashScript(t, bash, []string{"OC_CASE=" + tc}, script(bashRoot(t, flavor, t.TempDir())))
		})
	}
}

// TestOpencodePortBash exercises opencodePortHelper verbatim: the derived port
// is kept when free, shifted when a foreign listener holds it, and NEVER moved
// while this workspace's own service is alive (moving it would stop the server
// under a running TUI).
func TestOpencodePortBash(t *testing.T) {
	bash, flavor, _ := bashHost(t)
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("ss (iproute2) not available: the port helper's probe cannot be exercised here")
	}
	// a live listener stands in for a foreign service
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot bind a probe listener: %v", err)
	}
	defer ln.Close()
	busyPort := ln.Addr().(*net.TCPAddr).Port

	script := func(root string) string {
		return `export PATH=/usr/bin:/bin:$PATH
set -u
fail() { echo "FAIL[$OC_CASE]: $2" >&2; exit 1; }
root=` + strconv.Quote(root) + `
ocst="$root/state"
mkdir -p "$ocst/state/opencode" "$ocst/config/opencode" || fail setup mkdir
` + opencodePortHelper + `
case "$OC_CASE" in
free)
	p=$(ocport 25000) || fail free helper
	[ "$p" = 25000 ] || fail free "free base moved: $p"
	;;
busy)
	p=$(ocport "$OC_BUSY") || fail busy helper
	[ "$p" -gt "$OC_BUSY" ] || fail busy "busy base not shifted: $p (busy $OC_BUSY)"
	;;
ours)
	echo "{\"pid\": $$}" > "$ocst/state/opencode/service.json"
	p=$(ocport "$OC_BUSY") || fail ours helper
	[ "$p" = "$OC_BUSY" ] || fail ours "live service port moved: $p (busy $OC_BUSY)"
	;;
*)
	fail setup "unknown OC_CASE: $OC_CASE"
	;;
esac`
	}

	for _, tc := range []string{"free", "busy", "ours"} {
		t.Run(tc, func(t *testing.T) {
			runBashScript(t, bash,
				[]string{"OC_CASE=" + tc, "OC_BUSY=" + strconv.Itoa(busyPort)},
				script(bashRoot(t, flavor, t.TempDir())))
		})
	}
}
