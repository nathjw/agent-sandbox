package agents

import (
	"bytes"
	"encoding/json"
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

func TestOpencodeRunShapeStateLinking(t *testing.T) {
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
		"oclink() {",                        // the helper, defined inline
		`oclink "$HOME/.config/opencode" "$ocst/config"`,
		`oclink "$HOME/.local/share/opencode" "$ocst/data"`,
		`oclink "$HOME/.local/state/opencode" "$ocst/state"`,
		"rootfs-backup-",                // backup-not-destroy discipline
		`mv "$p" "$ocst/rootfs-backup-`, // move aside, never rm
		`cp -f {agentHome}/opencode.json ~/.config/opencode/opencode.json 2>/dev/null`,
		`cp -f {agentHome}/cli.json ~/.config/opencode/cli.json 2>/dev/null`,
		`cp -rf {agentHome}/plugins/. ~/.config/opencode/plugins/ 2>/dev/null`,
	} {
		if !strings.Contains(run, want) {
			t.Errorf("opencode run shape missing %q:\n%s", want, run)
		}
	}
	if strings.Contains(run, "cache") {
		t.Errorf("opencode run shape must not touch ~/.cache (regenerable):\n%s", run)
	}
	// the helper must precede its first use, and the seed copies must come
	// after the links - they write through them into persistent storage
	helper := strings.Index(run, "oclink() {")
	firstCall := strings.Index(run, `oclink "$HOME`)
	seeds := strings.Index(run, `cp -f {agentHome}/opencode.json`)
	if helper < 0 || firstCall < 0 || seeds < 0 || helper > firstCall || firstCall > seeds {
		t.Errorf("opencode run shape ordering broken (helper=%d firstCall=%d seeds=%d):\n%s",
			helper, firstCall, seeds, run)
	}
	if !strings.HasSuffix(run, "opencode {args}") {
		t.Errorf("opencode run shape must end with the exec token, got:\n%s", run)
	}
	// the manifest must stay parseable with the helper spliced in: the run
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

// TestOpencodeStateLinkBash exercises opencodeStateLink verbatim under a
// real bash (the bug class this helper guards against shipped in the wild
// in a hand-rolled manifest: cp into the target without moving the real
// dir aside, so ln could not replace it and run-1 state was stranded).
// Skips when no usable bash is found or when the host cannot create
// symlinks at all (git-bash falls back to emulated links via
// winsymlinks:native, which still pass [ -L ] and readlink).
func TestOpencodeStateLinkBash(t *testing.T) {
	bash := findBash()
	if bash == "" {
		t.Skip("no bash on PATH or in the standard git-bash locations")
	}
	// One probe, three answers: the bash flavor, whether the toolbox
	// commands exist, and whether a symlink created by ln -sfnT to an
	// existing target is [ -L ]-true and readable through. /usr/bin is
	// pinned first — a native Windows coreutils on PATH shadows MSYS's ln.
	probe := `export PATH=/usr/bin:/bin:$PATH; export MSYS=winsymlinks:native
u=$(uname -s 2>/dev/null); d=$(mktemp -d) || { echo "PROBE no"; exit 0; }
mkdir -p "$d/t"; echo x > "$d/t/f"
ln -sfnT "$d/t" "$d/l" 2>/dev/null
if [ -L "$d/l" ] && [ "$(cat "$d/l/f")" = x ]; then s=ok; else s=no; fi
rm -rf "$d"; echo "$u $s"`
	out, err := exec.Command(bash, "-c", probe).Output()
	probeOut := strings.TrimSpace(string(out))
	if err != nil {
		t.Skipf("bash probe failed (%v): %s", err, probeOut)
	}
	fields := strings.Fields(probeOut)
	if len(fields) < 2 || fields[len(fields)-1] != "ok" {
		t.Skipf("host bash cannot create working symlinks (probe: %s)", probeOut)
	}
	flavor := fields[0]

	// Each case gets its own sandbox: fake $HOME, persistent state root,
	// and the helper sourced verbatim from the const. OC_CASE picks the
	// body; assertions run in-bash so symlink checks are judged by the
	// same layer that created the links.
	script := func(root string) string {
		return `export PATH=/usr/bin:/bin:$PATH; export MSYS=winsymlinks:native
set -u
fail() { echo "FAIL[$OC_CASE]: $2" >&2; exit 1; }
root=` + strconv.Quote(root) + `
export HOME="$root/home"
ocst="$root/state"
` + opencodeStateLink + `
# The run shape mkdirs the persistent roots and the $HOME parents before
# oclink; mirror that exactly. MSYS emulates links with the target stored
# in POSIX form, so readlink may spell the target normalized - accept both
# spellings via linktarget (a no-op where cygpath is absent).
mkdir -p "$ocst/config" "$ocst/data" "$ocst/state" "$HOME/.config" "$HOME/.local/share" "$HOME/.local/state" || fail setup mkdir
linktarget() { cygpath -u "$1" 2>/dev/null || echo "$1"; }
case "$OC_CASE" in
migrate)
	mkdir -p "$HOME/.config/opencode"; echo tok > "$HOME/.config/opencode/auth.json"
	oclink "$HOME/.config/opencode" "$ocst/config" || fail migrate oclink
	[ "$(cat "$ocst/config/auth.json")" = tok ] || fail migrate "contents not migrated to target"
	[ -L "$HOME/.config/opencode" ] || fail migrate "original path is not a symlink after migration"
	[ "$(cat "$HOME/.config/opencode/auth.json")" = tok ] || fail migrate "symlink does not resolve into the persistent target"
	[ "$(readlink "$HOME/.config/opencode")" = "$(linktarget "$ocst/config")" ] || fail migrate "symlink does not point at the target"
	n=$(ls -d "$ocst"/rootfs-backup-* 2>/dev/null | wc -l); [ "$n" -eq 1 ] || fail migrate "expected 1 rootfs-backup-*, got $n"
	[ -f "$ocst"/rootfs-backup-*/auth.json ] || fail migrate "original contents not preserved in the backup"
	[ "$(cat "$ocst"/rootfs-backup-*/auth.json)" = tok ] || fail migrate "backup contents corrupted"
	;;
repeat)
	echo tok > "$ocst/config/auth.json"
	ln -sfnT "$ocst/config" "$HOME/.config/opencode" || fail repeat "setup ln"
	oclink "$HOME/.config/opencode" "$ocst/config" || fail repeat "first oclink"
	oclink "$HOME/.config/opencode" "$ocst/config" || fail repeat "second oclink"
	[ -L "$HOME/.config/opencode" ] || fail repeat "symlink not intact after repeat"
	[ "$(readlink "$HOME/.config/opencode")" = "$(linktarget "$ocst/config")" ] || fail repeat "symlink retargeted"
	n=$(ls -d "$ocst"/rootfs-backup-* 2>/dev/null | wc -l); [ "$n" -eq 0 ] || fail repeat "repeat run created $n backup(s)"
	[ "$(cat "$ocst/config/auth.json")" = tok ] || fail repeat "target contents disturbed"
	;;
nonempty)
	mkdir -p "$HOME/.config/opencode"; echo stale > "$HOME/.config/opencode/auth.json"
	echo fresh > "$ocst/config/seed.json"
	oclink "$HOME/.config/opencode" "$ocst/config" || fail nonempty oclink
	[ "$(cat "$ocst/config/seed.json")" = fresh ] || fail nonempty "target contents disturbed"
	[ ! -e "$ocst/config/auth.json" ] || fail nonempty "real dir was merged into the non-empty target"
	[ -L "$HOME/.config/opencode" ] || fail nonempty "symlink missing after oclink"
	[ -f "$ocst"/rootfs-backup-*/auth.json ] || fail nonempty "original not preserved in a backup"
	;;
absent)
	[ ! -e "$HOME/.config/opencode" ] || fail absent "setup: path already exists"
	oclink "$HOME/.config/opencode" "$ocst/config" || fail absent oclink
	[ -L "$HOME/.config/opencode" ] || fail absent "symlink not created for absent path"
	n=$(ls -d "$ocst"/rootfs-backup-* 2>/dev/null | wc -l); [ "$n" -eq 0 ] || fail absent "backup created for absent path"
	;;
*)
	fail setup "unknown OC_CASE: $OC_CASE"
	;;
esac`
	}

	for _, tc := range []string{"migrate", "repeat", "nonempty", "absent"} {
		t.Run(tc, func(t *testing.T) {
			root := filepath.ToSlash(t.TempDir())
			if runtime.GOOS == "windows" {
				switch {
				case strings.Contains(flavor, "MINGW"),
					strings.Contains(flavor, "MSYS"),
					strings.Contains(flavor, "CYGWIN"):
					// drive-letter paths are valid MSYS paths as-is
				case strings.HasPrefix(flavor, "Linux"): // WSL bash
					root = wslPath(root)
					if root == "" {
						t.Skipf("cannot translate temp dir for WSL bash (flavor %s)", flavor)
					}
				default:
					t.Skipf("unrecognized bash flavor: %s", flavor)
				}
			}
			var stderr bytes.Buffer
			cmd := exec.Command(bash, "-s")
			cmd.Env = append(os.Environ(), "OC_CASE="+tc)
			cmd.Stdin = strings.NewReader(script(root))
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("case %s failed: %v\nstderr:\n%s", tc, err, stderr.String())
			}
		})
	}
}
