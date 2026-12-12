package harnesses

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBundleVerificationTimeout(t *testing.T) {
	for _, tc := range []struct {
		seconds  int
		valid    bool
		duration time.Duration
	}{{0, true, time.Minute}, {1, true, time.Second}, {600, true, 10 * time.Minute}, {-1, false, 0}, {601, false, 0}} {
		m := Manifest{Serve: "ao daemon", Health: "ao status", Port: 3011, URLPattern: `Address:\s*(http://\S+)`, Bundle: &BundleSpec{Root: "/home/agent/.ao/host", Executable: "resources/daemon/ao", Verify: "verify", VerifyTimeoutSeconds: tc.seconds}}
		err := m.Validate()
		if (err == nil) != tc.valid {
			t.Fatal(tc.seconds, err)
		}
		if tc.valid && m.Bundle.VerificationTimeout() != tc.duration {
			t.Fatal(tc.seconds, m.Bundle.VerificationTimeout())
		}
	}
}

func writeHarness(t *testing.T, root, name, manifest string) {
	t.Helper()
	dir := filepath.Join(root, "harnesses", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "harness.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadAndValidate(t *testing.T) {
	root := t.TempDir()
	writeHarness(t, root, "dsh", SeededHarness)
	m, dir, err := Load(root, "dsh")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "dsh" || m.Install == "" || m.Serve == "" || m.Health == "" {
		t.Errorf("manifest: %+v", m)
	}
	if m.Port != 3080 {
		t.Errorf("port = %d", m.Port)
	}
	if m.Home != "/data/.config/harness/dsh" || m.HomeEnv != "DSH_HOME" || m.LogFile != "web.log" {
		t.Errorf("home knobs: %+v", m)
	}
	if m.URLPattern != `dsh web:\s*(\S+)` {
		t.Errorf("urlPattern = %q", m.URLPattern)
	}
	if m.Env["DSH_PERMISSION_MODE"] != "danger-full-access" || m.Env["DSH_TELEMETRY_DISABLED"] != "1" || len(m.Env) != 2 {
		t.Errorf("env = %v", m.Env)
	}
	if m.Workdir != "/data/workspace" {
		t.Errorf("workdir = %q", m.Workdir)
	}
	if got := m.LogPath(); got != "/data/.config/harness/dsh/web.log" {
		t.Errorf("LogPath = %q", got)
	}
	if !strings.HasSuffix(dir, filepath.Join("harnesses", "dsh")) {
		t.Errorf("dir = %s", dir)
	}
}

func TestLoadMissingListsAvailable(t *testing.T) {
	root := t.TempDir()
	writeHarness(t, root, "dsh", SeededHarness)
	_, _, err := Load(root, "other")
	if err == nil || !strings.Contains(err.Error(), "available: dsh") {
		t.Errorf("missing harness error: %v", err)
	}
}

func TestLoadNoHarnessDir(t *testing.T) {
	root := t.TempDir()
	if _, _, err := Load(root, "dsh"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("empty root: %v", err)
	}
}

func TestLoadInvalidName(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"", "..", "con"} {
		if _, _, err := Load(root, name); err == nil {
			t.Errorf("name %q: expected error", name)
		}
	}
}

func TestValidateFailures(t *testing.T) {
	cases := []struct{ name, manifest, want string }{
		{"no-serve", `{"name":"x","health":"h","port":3080}`, "serve is required"},
		{"no-health", `{"name":"x","serve":"s --port {port}","port":3080}`, "health is required"},
		{"port-zero", `{"name":"x","serve":"s","health":"h","port":0}`, "port must be in 1..65535"},
		{"port-negative", `{"name":"x","serve":"s","health":"h","port":-1}`, "port must be in 1..65535"},
		{"port-too-big", `{"name":"x","serve":"s","health":"h","port":70000}`, "port must be in 1..65535"},
		{"no-urlPattern", `{"name":"x","serve":"s","health":"h","port":3080}`, "urlPattern or url is required"},
		{"url-conflict", `{"serve":"s","health":"h","port":3080,"urlPattern":"u","url":"http://127.0.0.1:3080/"}`, "set either"},
		{"remote-url", `{"serve":"s","health":"h","port":3080,"url":"http://example.com:3080/"}`, "url must use"},
		{"bad-service-type", `{"serve":"s","health":"h","port":3080,"url":"http://127.0.0.1:3080/","serviceType":"simple"}`, "serviceType must"},
		{"bad-install-timeout", `{"serve":"s","health":"h","port":3080,"url":"http://127.0.0.1:3080/","installTimeoutSeconds":3601}`, "installTimeoutSeconds"},
		{"bad-startup-timeout", `{"serve":"s","health":"h","port":3080,"url":"http://127.0.0.1:3080/","startupTimeoutSeconds":1801}`, "startupTimeoutSeconds"},
		{"logFile-without-home", `{"name":"x","serve":"s","health":"h","port":3080,"urlPattern":"u","logFile":"l.log"}`, "logFile requires home"},
		{"homeEnv-without-home", `{"name":"x","serve":"s","health":"h","port":3080,"urlPattern":"u","homeEnv":"H"}`, "homeEnv requires home"},
		{"bad-killMode", `{"name":"x","serve":"s","health":"h","port":3080,"urlPattern":"u","killMode":"bogus"}`, "killMode must be"},
	}
	root := t.TempDir()
	for _, c := range cases {
		writeHarness(t, root, c.name, c.manifest)
		_, _, err := Load(root, c.name)
		if err == nil {
			t.Errorf("%s: expected error containing %q", c.name, c.want)
		} else if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want error containing %q", c.name, err, c.want)
		}
	}
	// the valid port boundaries pass: the full 1..65535 range is accepted
	for _, port := range []int{1, 65535} {
		m := &Manifest{Name: "x", Serve: "s --port {port}", Health: "h", Port: port, URLPattern: "u"}
		if err := m.Validate(); err != nil {
			t.Errorf("boundary port %d must pass validation: %v", port, err)
		}
	}
	// every declared killMode value passes
	for _, km := range []string{"", "process", "control-group", "mixed"} {
		m := &Manifest{Name: "x", Serve: "s", Health: "h", Port: 1, URLPattern: "u", KillMode: km}
		if err := m.Validate(); err != nil {
			t.Errorf("killMode %q must pass validation: %v", km, err)
		}
	}
}

func TestRenderOneshotHarness(t *testing.T) {
	m := &Manifest{Serve: "docker compose up -d", Health: "curl -fsS http://127.0.0.1:{port}/api/ready", Port: 8787,
		URL: "http://127.0.0.1:8787/", ServiceType: "oneshot", StartupTimeoutSeconds: 300, InstallTimeoutSeconds: 1200}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	unit := m.RenderUnit("asb-harness-artex.service")
	for _, want := range []string{"Type=oneshot", "RemainAfterExit=yes", "TimeoutStartSec=300", "ExecStart=/bin/bash -lc 'docker compose up -d'"} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	if m.InstallTimeout() != 20*time.Minute || m.StartupTimeout() != 5*time.Minute {
		t.Errorf("timeouts = %s, %s", m.InstallTimeout(), m.StartupTimeout())
	}
}

func TestRenderPortTokens(t *testing.T) {
	// zero occurrences: unchanged
	m := &Manifest{Serve: "dsh --no-open", Health: "curl localhost"}
	if got := m.RenderServe(3080); got != "dsh --no-open" {
		t.Errorf("RenderServe no token: %q", got)
	}
	if got := m.RenderHealth(3080); got != "curl localhost" {
		t.Errorf("RenderHealth no token: %q", got)
	}
	// one occurrence
	m = &Manifest{Serve: "dsh --port {port}", Health: "curl -so /dev/null http://127.0.0.1:{port}/"}
	if got := m.RenderServe(3080); got != "dsh --port 3080" {
		t.Errorf("RenderServe: %q", got)
	}
	if got := m.RenderHealth(8080); got != "curl -so /dev/null http://127.0.0.1:8080/" {
		t.Errorf("RenderHealth: %q", got)
	}
	// multiple occurrences
	m = &Manifest{Serve: "run {port} --log {port}.log --state {port}.state"}
	if got := m.RenderServe(42); got != "run 42 --log 42.log --state 42.state" {
		t.Errorf("RenderServe multiple: %q", got)
	}
	// any integer port substitutes verbatim — 0 and the 1..65535 bounds
	// included (Validate rejects out-of-range ports; the renderer is
	// value-agnostic), and a token followed by alphanumerics is not
	// partially replaced
	m = &Manifest{Serve: "svc --port {port}", Health: "curl 127.0.0.1:{port}/x{port}"}
	if got := m.RenderServe(0); got != "svc --port 0" {
		t.Errorf("RenderServe port 0: %q", got)
	}
	if got := m.RenderHealth(0); got != "curl 127.0.0.1:0/x0" {
		t.Errorf("RenderHealth port 0: %q", got)
	}
	if got := m.RenderServe(65535); got != "svc --port 65535" {
		t.Errorf("RenderServe port 65535: %q", got)
	}
	if got := m.RenderHealth(65535); got != "curl 127.0.0.1:65535/x65535" {
		t.Errorf("RenderHealth port 65535: %q", got)
	}
}

// dshUnitGolden pins the EXACT dsh unit output: User=agent, env lines
// sorted by key (the homeEnv/home pair merged into the manifest's env),
// WorkingDirectory, the POSIX-single-quoted ExecStart, the home-anchored
// append pair, and the [Install] section — byte-stable so the pushed unit
// only changes when the renderer does.
const dshUnitGolden = `[Unit]
Description=asb harness: dsh web
After=network.target

[Service]
User=agent
Environment=DSH_HOME=/data/.config/harness/dsh
Environment=DSH_PERMISSION_MODE=danger-full-access
Environment=DSH_TELEMETRY_DISABLED=1
WorkingDirectory=/data/workspace
ExecStart=/bin/bash -lc 'dsh --profile web --no-open --port 3080'
Restart=on-failure
StandardOutput=append:/data/.config/harness/dsh/web.log
StandardError=append:/data/.config/harness/dsh/web.log

[Install]
WantedBy=multi-user.target
`

func TestRenderUnitDshGolden(t *testing.T) {
	root := t.TempDir()
	writeHarness(t, root, "dsh", SeededHarness)
	m, _, err := Load(root, "dsh")
	if err != nil {
		t.Fatal(err)
	}
	if got := m.RenderUnit("asb-dsh-web.service"); got != dshUnitGolden {
		t.Errorf("unit mismatch:\ngot:\n%s\nwant:\n%s", got, dshUnitGolden)
	}
}

func TestRenderUnitVariants(t *testing.T) {
	// env renders sorted by key (ALPHA < MID < ZEBRA); no home → no
	// append lines; empty Workdir → no WorkingDirectory line.
	m := &Manifest{
		Name:       "svc",
		Serve:      "svc --port {port}",
		Health:     "curl 127.0.0.1:{port}",
		Port:       8080,
		URLPattern: "u",
		Env:        map[string]string{"ZEBRA": "z", "ALPHA": "a", "MID": "m"},
	}
	unit := m.RenderUnit("asb-svc-web.service")
	for _, want := range []string{"User=agent", "Environment=ALPHA=a", "Environment=MID=m", "Environment=ZEBRA=z"} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "WorkingDirectory") {
		t.Errorf("empty Workdir must omit the line:\n%s", unit)
	}
	if strings.Contains(unit, "StandardOutput") || strings.Contains(unit, "StandardError") {
		t.Errorf("no home must omit the append lines:\n%s", unit)
	}
	if i, j, k := strings.Index(unit, "Environment=ALPHA=a"),
		strings.Index(unit, "Environment=MID=m"),
		strings.Index(unit, "Environment=ZEBRA=z"); i > j || j > k {
		t.Errorf("env lines not sorted:\n%s", unit)
	}
	// HomeEnv merges into the env map at its sorted position, and a
	// home+logFile pair renders the append lines under the home
	hm := &Manifest{
		Name: "hm", Serve: "svc --port {port}", Health: "h", Port: 1,
		Home: "/data/h", HomeEnv: "MY_HOME", LogFile: "run.log", URLPattern: "u",
		Env: map[string]string{"ZEBRA": "z"},
	}
	u := hm.RenderUnit("asb-hm-web.service")
	if !strings.Contains(u, "Environment=MY_HOME=/data/h") || !strings.Contains(u, "Environment=ZEBRA=z") {
		t.Errorf("homeEnv merge missing:\n%s", u)
	}
	if i, j := strings.Index(u, "Environment=MY_HOME="), strings.Index(u, "Environment=ZEBRA="); i > j {
		t.Errorf("merged env not sorted:\n%s", u)
	}
	if !strings.Contains(u, "StandardOutput=append:/data/h/run.log") ||
		!strings.Contains(u, "StandardError=append:/data/h/run.log") {
		t.Errorf("append lines missing:\n%s", u)
	}
	// an empty LogFile under a set home is no capture path either —
	// LogPath needs both halves
	empty := &Manifest{Name: "e", Serve: "s", Health: "h", Port: 1, Home: "/data/h", URLPattern: "u"}
	if u := empty.RenderUnit("asb-e-web.service"); strings.Contains(u, "append:") {
		t.Errorf("empty LogFile must omit the append lines:\n%s", u)
	}
	// home WITHOUT homeEnv: no home env line rides (the map holds only the
	// manifest's env), and the append lines still render from home+logFile
	noEnv := &Manifest{
		Name: "ne", Serve: "svc --port {port}", Health: "h", Port: 1,
		Home: "/data/h", LogFile: "run.log", URLPattern: "u",
		Env: map[string]string{"ZEBRA": "z"},
	}
	u2 := noEnv.RenderUnit("asb-ne-web.service")
	if got := strings.Count(u2, "Environment="); got != 1 {
		t.Errorf("home without homeEnv must render exactly the manifest env, got %d Environment lines:\n%s", got, u2)
	}
	if !strings.Contains(u2, "Environment=ZEBRA=z") {
		t.Errorf("manifest env line missing:\n%s", u2)
	}
	if !strings.Contains(u2, "StandardOutput=append:/data/h/run.log") {
		t.Errorf("home without homeEnv must keep the append lines:\n%s", u2)
	}
	// ExecStart POSIX-single-quotes the rendered serve command: each
	// embedded ' becomes '\'' (guest.POSIXSingleQuote semantics)
	q := &Manifest{Name: "q", Serve: `awk '{print $1}' --port {port}`, Port: 3080}
	wantExec := `ExecStart=/bin/bash -lc 'awk '\''{print $1}'\'' --port 3080'`
	if got := q.RenderUnit("asb-q-web.service"); !strings.Contains(got, wantExec) {
		t.Errorf("ExecStart quoting:\ngot:  %s\nwant: %s", got, wantExec)
	}
}

// PostStart renders as ExecStartPost (after ExecStart, before Restart) and
// KillMode renders verbatim; both are optional, so the dsh golden above
// stays byte-identical.
func TestRenderUnitPostStartAndKillMode(t *testing.T) {
	m := &Manifest{
		Name:       "svc",
		Serve:      "svc --port {port}",
		Health:     "h",
		Port:       3011,
		URLPattern: "u",
		PostStart:  "enable && pair",
		KillMode:   "process",
	}
	unit := m.RenderUnit("asb-svc-web.service")
	for _, want := range []string{
		"ExecStart=/bin/bash -lc 'svc --port 3011'",
		"ExecStartPost=/bin/bash -lc 'enable && pair'",
		"KillMode=process",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	if i, j := strings.Index(unit, "ExecStart="), strings.Index(unit, "ExecStartPost="); i < 0 || j < i {
		t.Errorf("ExecStartPost must follow ExecStart:\n%s", unit)
	}
	// embedded single quotes ride POSIXSingleQuote in the post-start line too
	q := &Manifest{Name: "q", Serve: "s", Health: "h", Port: 1, URLPattern: "u", PostStart: `sh -c 'x'`}
	if got := q.RenderUnit("asb-q-web.service"); !strings.Contains(got, `ExecStartPost=/bin/bash -lc 'sh -c '\''x'\'''`) {
		t.Errorf("ExecStartPost quoting:\n%s", got)
	}
}

func TestSeededHarness(t *testing.T) {
	names := SeedHarnessNames()
	if len(names) != 1 || names[0] != "dsh" {
		t.Fatalf("seed set: %v", names)
	}
	raw, ok := SeedHarness("dsh")
	if !ok {
		t.Fatal("dsh not seeded")
	}
	if raw != SeededHarness {
		t.Errorf("SeedHarness(dsh) does not match the SeededHarness const")
	}
	var parsed Manifest
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("seed unparseable: %v", err)
	}
	if err := parsed.Validate(); err != nil {
		t.Errorf("seed fails Manifest validation: %v", err)
	}
	if parsed.Name != "dsh" || parsed.Port != 3080 || parsed.Workdir != "/data/workspace" {
		t.Errorf("seed fields: %+v", parsed)
	}
	if parsed.Home != "/data/.config/harness/dsh" || parsed.HomeEnv != "DSH_HOME" ||
		parsed.LogFile != "web.log" || parsed.URLPattern != `dsh web:\s*(\S+)` {
		t.Errorf("seed home knobs: %+v", parsed)
	}
	if len(parsed.Env) != 2 || parsed.Env["DSH_PERMISSION_MODE"] != "danger-full-access" || parsed.Env["DSH_TELEMETRY_DISABLED"] != "1" {
		t.Errorf("seed env: %+v", parsed.Env)
	}
	// pinned exact lines
	if !strings.Contains(SeededHarness, `"install": "dsh --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @deepseek-ai/dsh"`) {
		t.Errorf("install line: %s", SeededHarness)
	}
	if !strings.Contains(SeededHarness, `"serve": "dsh --profile web --no-open --port {port}"`) {
		t.Errorf("serve line: %s", SeededHarness)
	}
	if !strings.Contains(SeededHarness, `"health": "curl -so /dev/null -w '%{http_code}' http://127.0.0.1:{port}/ | grep -qE '200|401|302'"`) {
		t.Errorf("health line: %s", SeededHarness)
	}
	if !strings.Contains(SeededHarness, `"home": "/data/.config/harness/dsh"`) {
		t.Errorf("home line: %s", SeededHarness)
	}
	if !strings.Contains(SeededHarness, `"homeEnv": "DSH_HOME"`) {
		t.Errorf("homeEnv line: %s", SeededHarness)
	}
	if !strings.Contains(SeededHarness, `"logFile": "web.log"`) {
		t.Errorf("logFile line: %s", SeededHarness)
	}
	if !strings.Contains(SeededHarness, `"urlPattern": "dsh web:\\s*(\\S+)"`) {
		t.Errorf("urlPattern line: %s", SeededHarness)
	}
	if _, ok := SeedHarness("nope"); ok {
		t.Errorf("unknown harness seeded")
	}
}

// TestLogPath pins the join rule: Home + "/" + LogFile when both are set,
// "" when either half is missing (the unit then logs to journald only).
func TestLogPath(t *testing.T) {
	if got := (&Manifest{Home: "/data/h", LogFile: "run.log"}).LogPath(); got != "/data/h/run.log" {
		t.Errorf("LogPath = %q, want /data/h/run.log", got)
	}
	if got := (&Manifest{Home: "/data/h"}).LogPath(); got != "" {
		t.Errorf("LogPath without logFile = %q, want empty", got)
	}
	if got := (&Manifest{LogFile: "run.log"}).LogPath(); got != "" {
		t.Errorf("LogPath without home = %q, want empty", got)
	}
}

// TestSeededHarnessMatchesConfigRepo pins byte-equality between the
// SeededHarness const and the config repo's checked-in harness.json — the
// const seeds fresh state roots, the repo file mirrors into existing ones,
// and the two must ship IDENTICAL bytes. Skipped when the sibling checkout
// is absent (the pin lives in both repos).
func TestSeededHarnessMatchesConfigRepo(t *testing.T) {
	p := filepath.Join("..", "..", "..", "agent-sandbox-config", "harnesses", "dsh", "harness.json")
	raw, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		t.Skipf("config repo checkout not found at %s", p)
	}
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != SeededHarness {
		t.Errorf("seed drift vs %s (repo SHA-256 %x):\nconst:\n%s\nrepo:\n%s",
			p, sha256.Sum256(raw), SeededHarness, raw)
	}
}

// TestOrchestratorConfigRepoManifest validates the checked-in orchestrator
// manifest when the sibling config-repo checkout is present (the same
// skip-if-absent rule as the dsh byte pin). It pins the three fields the
// desktop-client flow relies on: postStart, credentialPattern, killMode.
func TestOrchestratorConfigRepoManifest(t *testing.T) {
	p := filepath.Join("..", "..", "..", "agent-sandbox-config", "harnesses", "orchestrator", "harness.json")
	raw, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		t.Skipf("config repo checkout not found at %s", p)
	}
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse %s: %v", p, err)
	}
	m.Name = "orchestrator"
	if err := m.Validate(); err != nil {
		t.Fatalf("orchestrator manifest fails validation: %v", err)
	}
	if m.PostStart == "" || m.CredentialPattern == "" || m.KillMode != "process" {
		t.Errorf("orchestrator manifest missing desktop-flow fields: postStart=%q credentialPattern=%q killMode=%q",
			m.PostStart, m.CredentialPattern, m.KillMode)
	}
}

func TestConfigDirAndHasConfig(t *testing.T) {
	root := t.TempDir()
	if HasConfig(root, "dsh") {
		t.Errorf("absent config reported present")
	}
	dir := ConfigDir(root, "dsh")
	if !strings.HasSuffix(dir, filepath.Join("harnesses", "dsh", "config")) {
		t.Errorf("ConfigDir = %s", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if !HasConfig(root, "dsh") {
		t.Errorf("existing config reported absent")
	}
}
