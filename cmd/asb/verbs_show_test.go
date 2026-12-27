// `asb show` pins: the view carries the record's own facts (identity,
// network derived from the CIDR octet, sizing, workspace disk, CA, secrets,
// workspaces) and degrades to Unknown VM states without a VM runtime.
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"asb/internal/cli"
	"asb/internal/secrets"
	"asb/internal/state"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
)

// showState is the fixture: a fully-populated record (both VMs, a nested
// sandbox, a workspace disk, two workspaces, a host service, a harness).
func showState(id string) *state.State {
	hostPath := "/home/me/myrepo"
	return &state.State{
		SchemaVersion: state.SchemaVersion,
		ID:            id,
		Status:        state.StatusReady,
		CreatedAt:     time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC),
		UpdatedAt:     time.Date(2026, 10, 22, 18, 30, 0, 0, time.UTC),
		VMS: &state.VMS{
			Sandbox:   state.VMRef{Name: "asb-" + id + "-sbx-a1b2", IP: "10.42.7.10"},
			Gateway:   state.VMRef{Name: "asb-" + id + "-gw-a1b2", IP: "10.42.7.2"},
			VSwitch:   "asb-net-" + id,
			CIDROctet: 7,
		},
		Config: state.Config{
			ProfileName: "default",
			Sizing: state.Sizing{
				CPUs: 8, MemoryBytes: 16 << 30, DiskBytes: 50 << 30, WorkspaceDiskBytes: 60 << 30,
			},
			ConsolePassword: "pw",
			Nested:          true,
		},
		WorkspaceDisk: &state.WorkspaceDisk{
			Path: "/var/lib/libvirt/asb/workspaces/" + id + ".qcow2", SizeBytes: 60 << 30,
		},
		Security:     state.Security{CAFingerprint: "9f2c1a", CAMaterialHash: "x"},
		HostServices: []state.HostService{{Name: "dsh", Port: 8080}},
		DirectRules: []state.DirectRule{
			{IP: "192.168.1.50", Port: 22},
			{IP: "192.168.1.50", Port: 2222},
		},
		Workspaces: []state.Workspace{
			{
				Name: "default", InVmPath: "/data/workspace/default", HostPath: &hostPath,
				Agent: "claude", Agents: map[string]state.AgentStamp{"claude": {}, "codex": {}},
			},
			{
				Name: "second", InVmPath: "/data/workspace/second",
				Agent: "opencode", Agents: map[string]state.AgentStamp{"opencode": {}},
			},
		},
		Harnesses: map[string]string{"dsh": "asb-" + id + "-sbx-a1b2"},
	}
}

// captureShow runs the show verb with the console's Out swapped to a buffer.
// Flags are parsed explicitly: runLeaf drives RunE directly, so cobra's own
// flag parsing (which normally happens in Execute) must be done here.
func captureShow(t *testing.T, args ...string) string {
	t.Helper()
	c := newShowCmd()
	if err := c.ParseFlags(args); err != nil {
		t.Fatalf("show flag parse: %v", err)
	}
	positional := c.Flags().Args()
	var buf bytes.Buffer
	old := env.Console.Out
	env.Console.Out = &buf
	t.Cleanup(func() { env.Console.Out = old })
	if got := mapExit(runLeaf(t, c, positional...)); got != cli.ExitOK {
		t.Fatalf("show exit = %d, want 0", got)
	}
	return buf.String()
}

// buildShowView is the single source both renderers read: identity, the
// network derived from the CIDR octet, both VM rows, sizing, the disk, the
// CA, and the collections.
func TestShowViewCarriesTheRecord(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	st := showState("demo")
	if err := state.NewStore(e.SandboxDir("demo")).Save(st); err != nil {
		t.Fatal(err)
	}
	// reload: Save stamps UpdatedAt, so the view must read the PERSISTED
	// record rather than the in-memory fixture
	loaded, err := state.NewStore(e.SandboxDir("demo")).Load()
	if err != nil {
		t.Fatal(err)
	}
	v := buildShowView("demo", loaded)

	if v.ID != "demo" || v.Status != state.StatusReady {
		t.Errorf("identity = %q/%q, want demo/Ready", v.ID, v.Status)
	}
	if v.Profile != "default" || v.Agent != "claude" || !v.Nested {
		t.Errorf("config = profile %q agent %q nested %v, want default/claude/true", v.Profile, v.Agent, v.Nested)
	}
	if v.Network.Subnet != "10.42.7.0/24" || v.Network.Switch != "asb-net-demo" || v.Network.Egress != "192.168.64.7" {
		t.Errorf("network = %+v, want 10.42.7.0/24 on asb-net-demo egress 192.168.64.7", v.Network)
	}
	// no VM runtime in a unit test: the snapshot degrades to Unknown, but the
	// names + IPs still come from the record
	if v.VMs.Sandbox.Name != "asb-demo-sbx-a1b2" || v.VMs.Sandbox.IP != "10.42.7.10" {
		t.Errorf("sandbox vm = %+v, want the record's name+ip", v.VMs.Sandbox)
	}
	if v.VMs.Sandbox.State != "Unknown" || v.VMs.Gateway.State != "Unknown" {
		t.Errorf("vm states = %q/%q, want Unknown/Unknown (no runtime)", v.VMs.Sandbox.State, v.VMs.Gateway.State)
	}
	if v.Sizing.CPUs != 8 || v.Sizing.MemoryBytes != 16<<30 {
		t.Errorf("sizing = %+v, want the record's", v.Sizing)
	}
	if v.WorkspaceDisk == nil || v.WorkspaceDisk.Path != "/var/lib/libvirt/asb/workspaces/demo.qcow2" {
		t.Errorf("workspace disk = %+v, want the record's path", v.WorkspaceDisk)
	}
	if v.CAFingerprint != "9f2c1a" {
		t.Errorf("ca = %q, want 9f2c1a", v.CAFingerprint)
	}
	if len(v.Workspaces) != 2 || v.Workspaces[0].Agents[1] != "codex" {
		t.Errorf("workspaces = %+v, want 2 with the sorted agent set", v.Workspaces)
	}
	if len(v.HostServices) != 1 || v.HostServices[0].Name != "dsh" {
		t.Errorf("host services = %+v, want dsh:8080", v.HostServices)
	}
	if len(v.Harnesses) != 1 || v.Harnesses[0] != "dsh" {
		t.Errorf("harnesses = %v, want [dsh]", v.Harnesses)
	}
	if len(v.DirectRules) != 2 || v.DirectRules[0].IP != "192.168.1.50" {
		t.Errorf("direct rules = %+v, want the record's pairs", v.DirectRules)
	}
}

// directEgressCell groups ports per IP and marks the proxy-only posture.
// A sandbox created with opt-in wss grants exposes the audited grant set in
// both views; a sandbox without grants omits the line (byte-stable pipes).
func TestShowWebSocketGrants(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	st := showState("wsdemo")
	st.WebSocketGrants = []state.WebSocketGrant{{
		Host: "ws.example.com", Port: 443, PathPrefix: "/v1/stream", Subprotocols: []string{"json"},
	}}
	if err := state.NewStore(e.SandboxDir("wsdemo")).Save(st); err != nil {
		t.Fatal(err)
	}
	plain := captureShow(t, "wsdemo")
	if !strings.Contains(plain, "webSocket") || !strings.Contains(plain, "ws.example.com:443 /v1/stream (json)") {
		t.Errorf("show text missing the wss grant:\n%s", plain)
	}
	raw := captureShow(t, "wsdemo", "--json")
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("show --json is not JSON: %v\n%s", err, raw)
	}
	if _, ok := got["webSocketGrants"]; !ok {
		t.Errorf("show --json missing webSocketGrants:\n%s", raw)
	}
	if err := state.NewStore(e.SandboxDir("nows")).Save(showState("nows")); err != nil {
		t.Fatal(err)
	}
	// text: the line is omitted when empty (byte-stable output for an unused
	// feature)...
	if out := captureShow(t, "nows"); strings.Contains(out, "webSocket") {
		t.Errorf("no-grant sandbox must omit the webSocket line:\n%s", out)
	}
	// ...JSON: the key is ALWAYS present (matching directRules), as an empty
	// array rather than an absent field.
	raw = captureShow(t, "nows", "--json")
	got = map[string]any{}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("show --json is not JSON: %v\n%s", err, raw)
	}
	arr, ok := got["webSocketGrants"].([]any)
	if !ok {
		t.Errorf("show --json must always carry a webSocketGrants array:\n%s", raw)
	} else if len(arr) != 0 {
		t.Errorf("no-grant webSocketGrants = %v, want []", arr)
	}
}

func TestDirectEgressCell(t *testing.T) {
	cases := []struct {
		in   []state.DirectRule
		want string
	}{
		{nil, "none (proxy only)"},
		{[]state.DirectRule{}, "none (proxy only)"},
		{[]state.DirectRule{{IP: "192.168.1.50", Port: 22}}, "192.168.1.50:22"},
		{[]state.DirectRule{
			{IP: "192.168.1.51", Port: 23},
			{IP: "192.168.1.50", Port: 2222},
			{IP: "192.168.1.50", Port: 22},
		}, "192.168.1.50:2222,22  192.168.1.51:23"},
	}
	for _, c := range cases {
		if got := directEgressCell(c.in); got != c.want {
			t.Errorf("directEgressCell(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A ProvisioningFailed record with no VMs still renders (dashes, not a
// panic): the state file exists, so `show` must not deref a nil VMS.
func TestShowViewWithoutVMs(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	st := &state.State{
		SchemaVersion: state.SchemaVersion, ID: "half",
		Status: state.StatusProvisioningFailed,
	}
	if err := state.NewStore(e.SandboxDir("half")).Save(st); err != nil {
		t.Fatal(err)
	}
	loaded, err := state.NewStore(e.SandboxDir("half")).Load()
	if err != nil {
		t.Fatal(err)
	}
	v := buildShowView("half", loaded)
	if v.VMs.Sandbox.Name != "-" || v.VMs.Gateway.Name != "-" {
		t.Errorf("vm rows = %+v, want dashes", v.VMs)
	}
	if v.Network.Subnet != "-" {
		t.Errorf("subnet = %q, want -", v.Network.Subnet)
	}
	out := renderShow(v, true)
	if !strings.Contains(out, "Sandbox 'half'  (ProvisioningFailed)") {
		t.Errorf("renderShow missing the identity line:\n%s", out)
	}
}

// effectiveSecretLabels is the same global-overlaid-by-sandbox merge
// `asb secret list` shows, labelled with each binding's source, deduped.
func TestShowEffectiveSecretLabels(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	ensureStoreKey(t)
	seedSandbox(t, "sbx")
	store := secrets.NewStore(e.StateRoot)
	globalBinding := state.BindingRecord{
		LogicalName: "anthropic", HeaderName: "Authorization", TargetHostPattern: "api.anthropic.com", Scheme: "bearer",
	}
	localBinding := state.BindingRecord{
		LogicalName: "github-token", HeaderName: "Authorization", TargetHostPattern: "api.github.com", Scheme: "token",
	}
	if err := store.Set(secrets.GlobalScope, "anthropic", secrets.NewSecret("g"), []state.BindingRecord{globalBinding}); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("sbx", "github-token", secrets.NewSecret("l"), []state.BindingRecord{localBinding}); err != nil {
		t.Fatal(err)
	}
	got := effectiveSecretLabels("sbx")
	want := []string{"anthropic (global)", "github-token (sandbox)"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("effectiveSecretLabels = %v, want %v", got, want)
	}
	// a sandbox with no local secrets still sees the global set
	if got := effectiveSecretLabels("other"); len(got) != 1 || got[0] != "anthropic (global)" {
		t.Errorf("global-only = %v, want [anthropic (global)]", got)
	}
	publisher := &state.State{ID: "sbx", Config: state.Config{Tailnet: &state.TailnetBinding{Harness: "tailnet"}}}
	v := buildShowView(publisher.ID, publisher)
	if !v.SecretsExcluded || v.SecretsUnavailable || v.Secrets == nil || len(v.Secrets) != 0 {
		t.Errorf("publisher reports host bindings: %v", v.Secrets)
	}
	for _, plain := range []bool{true, false} {
		out := renderShow(v, plain)
		if !strings.Contains(out, "excluded for managed publishers") || strings.Contains(out, "anthropic (global)") || strings.Contains(out, "github-token (sandbox)") {
			t.Errorf("misleading publisher secret labels, plain=%v", plain)
		}
	}
}

func TestShowUnavailableSecretMetadata(t *testing.T) {
	withEnv(t, testEnv(t))
	st := &state.State{ID: "demo"}
	if v := buildShowView(st.ID, st); v.SecretsUnavailable || v.Secrets == nil || len(v.Secrets) != 0 {
		t.Fatal("an empty secret store should be available")
	}
	for scope, body := range map[string]string{"_global": `[{"logicalName":"api"}]`, st.ID: "{"} {
		dir := filepath.Join(env.StateRoot, "secrets", scope)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "api.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	v := buildShowView(st.ID, st)
	if !v.SecretsUnavailable || v.Secrets == nil || len(v.Secrets) != 0 {
		t.Fatalf("show reports a partial secret list: %v", v.Secrets)
	}
	for _, plain := range []bool{true, false} {
		if out := renderShow(v, plain); !strings.Contains(out, "unavailable") || strings.Contains(out, "api (global)") {
			t.Fatalf("misleading secret metadata: %s", out)
		}
	}
}

// sizeText uses the ParseSize grammar so the value round-trips into
// `asb resize`; an uneven byte count falls back to raw bytes.
func TestShowSizeText(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		want string
	}{
		{16 << 30, "16G"}, {50 << 30, "50G"}, {2 << 20, "2M"}, {1 << 40, "1T"},
		{1536 << 20, "1536M"}, // divides by M but not by G
		{0, "0"}, {-5, "0"},
		{(1 << 30) + 1, "1073741825"}, // uneven → raw bytes
	} {
		if got := sizeText(tc.in); got != tc.want {
			t.Errorf("sizeText(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// The JSON view is the same struct the text renderer reads (no drift), and
// it round-trips through encoding/json.
func TestShowJSONShape(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	if err := state.NewStore(e.SandboxDir("demo")).Save(showState("demo")); err != nil {
		t.Fatal(err)
	}
	raw := captureShow(t, "demo", "--json")
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("show --json is not JSON: %v\n%s", err, raw)
	}
	for _, key := range []string{"id", "status", "createdAt", "profile", "agent", "nested", "network", "vms", "sizing", "workspaceDisk", "caFingerprint", "secrets", "workspaces", "hostServices", "harnesses"} {
		if _, ok := got[key]; !ok {
			t.Errorf("show --json missing key %q", key)
		}
	}
	net, _ := got["network"].(map[string]any)
	if net["subnet"] != "10.42.7.0/24" {
		t.Errorf("json network.subnet = %v, want 10.42.7.0/24", net["subnet"])
	}
}

// The text view renders every block, with the record's values.
func TestShowTextRender(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	if err := state.NewStore(e.SandboxDir("demo")).Save(showState("demo")); err != nil {
		t.Fatal(err)
	}
	out := captureShow(t, "demo")
	for _, want := range []string{
		"Sandbox 'demo'  (Ready)",
		"profile        default",
		"agent          claude",
		"nested         yes",
		"10.42.7.0/24 on asb-net-demo, egress 192.168.64.7",
		"asb-demo-sbx-a1b2",
		"cpus=8 memory=16G disk=50G workspace-disk=60G",
		"/var/lib/libvirt/asb/workspaces/demo.qcow2 (60G)",
		"ca             9f2c1a",
		"secrets        none",
		"workspaces",
		"default    claude (also: codex)   /home/me/myrepo",
		"host services",
		"dsh        port 8080",
		"harnesses",
		"state file",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("show output missing %q:\n%s", want, out)
		}
	}
}

// The styled layout (a color tty) groups the record into titled sections
// with a VM table; the plain layout stays flat and rule-free.
func TestShowStyledSections(t *testing.T) {
	v := buildShowViewForTest(t, "demo")
	styled := renderShow(v, false)
	for _, want := range []string{
		"asb — sandbox 'demo'", "● Ready",
		"IDENTITY", "NETWORK", "STORAGE", "SECURITY", "WORKSPACES", "GATEWAY SERVICES",
		"ROLE", "ADDRESS", "STATE",
		"8 cpus  ·  16G memory  ·  50G disk",
		"state file",
	} {
		if !strings.Contains(styled, want) {
			t.Errorf("styled output missing %q:\n%s", want, styled)
		}
	}
	// the plain path must NOT carry the section titles (byte-stable pipes)
	plain := renderShow(v, true)
	for _, unwanted := range []string{"IDENTITY", "GATEWAY SERVICES", "─"} {
		if strings.Contains(plain, unwanted) {
			t.Errorf("plain output must not carry %q:\n%s", unwanted, plain)
		}
	}
	// both renderers must carry the same facts
	for _, fact := range []string{"asb-demo-sbx-a1b2", "10.42.7.10", "9f2c1a", "/home/me/myrepo"} {
		if !strings.Contains(styled, fact) || !strings.Contains(plain, fact) {
			t.Errorf("fact %q missing from one renderer", fact)
		}
	}
}

// buildShowViewForTest seeds + loads the fixture and assembles its view.
func buildShowViewForTest(t *testing.T, id string) showView {
	t.Helper()
	e := testEnv(t)
	withEnv(t, e)
	if err := state.NewStore(e.SandboxDir(id)).Save(showState(id)); err != nil {
		t.Fatal(err)
	}
	loaded, err := state.NewStore(e.SandboxDir(id)).Load()
	if err != nil {
		t.Fatal(err)
	}
	return buildShowView(id, loaded)
}

// stateStyle maps power states onto the palette: Running green, Unknown
// amber (couldn't ask), quiesced states dim (normal), anything else red.
func TestShowStateStyle(t *testing.T) {
	s := newShowStyles()
	for _, tc := range []struct {
		state string
		want  lipgloss.Style
	}{
		{"Running", s.ok}, {"Unknown", s.warn},
		{"Stopped", s.dim}, {"Saved", s.dim}, {"Paused", s.dim},
		{"Bogus", s.bad},
	} {
		if got := s.stateStyle(tc.state); got.GetForeground() != tc.want.GetForeground() {
			t.Errorf("stateStyle(%q) foreground = %v, want %v", tc.state, got.GetForeground(), tc.want.GetForeground())
		}
	}
}

// An unknown sandbox is a failure (1), never an empty view.
func TestShowUnknownSandbox(t *testing.T) {
	withEnv(t, testEnv(t))
	got := mapExit(runLeaf(t, newShowCmd(), "ghost"))
	if got != cli.ExitFailure {
		t.Errorf("show ghost exit = %d, want %d", got, cli.ExitFailure)
	}
}

// `show` is gate-free: it renders the record without a VM runtime (the
// VM states degrade to Unknown). Same declarative allowlist as `list`.
func TestShowIsGateFree(t *testing.T) {
	root := newRoot()
	show := findChild(t, root, "show")
	if show == nil {
		t.Fatal("root missing the show verb")
	}
	if !isGateFree(show) {
		t.Error("show must be gate-free (works without a VM runtime)")
	}
	// and it rejects extra positionals like every other <id> verb
	if err := show.Args(show, []string{"a", "b"}); err == nil {
		t.Error("show accepted two positionals")
	}
}

func TestShowAllowedHosts(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	st := showState("demo")
	st.Refresh.AllowlistHash = "previous"
	st.Refresh.AllowedHosts = []string{"old.example"}
	store := state.NewStore(e.SandboxDir(st.ID))
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	read := func() showAllowedHosts {
		t.Helper()
		var v showView
		if err := json.Unmarshal([]byte(captureShow(t, "demo", "--json")), &v); err != nil {
			t.Fatal(err)
		}
		return v.AllowedHosts
	}
	if got := read(); got.Profile != nil || !slices.Equal(got.Applied, st.Refresh.AllowedHosts) {
		t.Fatalf("missing profile: %+v", got)
	}
	dir := filepath.Join(e.StateRoot, "profiles", "default")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("profile.json", `{"distro":"ubuntu"}`)
	write("ports.json", `{"networkAllow":{"api":["api.test","*.example.org:8443"],"other":["api.test","git.test"]},"hostServices":[{"name":"example","port":3000}]}`)
	want := []string{"*.example.org:8443", "api.test", "git.test", "host.agent-sbx.internal:3000"}
	if got := read(); !slices.Equal(got.Profile, want) || !slices.Equal(got.Applied, st.Refresh.AllowedHosts) {
		t.Fatalf("changed profile: %+v", got)
	}
	write("ports.json", `{"networkAllow":{"api":["https://invalid"]}}`)
	if got := read(); got.Profile != nil {
		t.Fatalf("invalid profile: %+v", got)
	}
	write("ports.json", "{}")
	st.Refresh.AllowlistHash = ""
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Profile == nil || len(got.Profile) != 0 || got.Applied != nil {
		t.Fatalf("empty profile with invalidated snapshot: %+v", got)
	}
}

func TestTemplateWarningInDesktopViews(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	st := showState("demo")
	st.Refresh.TemplateImageHash = "old"
	if err := state.NewStore(e.SandboxDir("demo")).Save(st); err != nil {
		t.Fatal(err)
	}
	builds := &state.BuildInfo{}
	builds.Set(state.ImageKeySandbox, &state.TemplateBuildInfo{TemplateVmName: "new-template", ContentHash: "new"})
	if err := state.NewBuildInfoStore(e.StateRoot).Save(builds); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []*cobra.Command{newShowCmd(), newListCmd()} {
		var out bytes.Buffer
		old := env.Console.Out
		env.Console.Out = &out
		if err := cmd.ParseFlags([]string{"--json"}); err != nil {
			t.Fatal(err)
		}
		var args []string
		if cmd.Name() == "show" {
			args = []string{"demo"}
		}
		code := mapExit(runLeaf(t, cmd, args...))
		env.Console.Out = old
		if code != cli.ExitOK || !strings.Contains(out.String(), `"templatesChanged": true`) {
			t.Fatalf("%s: exit %d, got %s", cmd.Name(), code, out.String())
		}
	}
}

func TestShowPendingPublisherGrants(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	st := showState("pending")
	st.Refresh.PublisherPolicyPending = true
	st.TailscaleRelays = []string{"derp1a.tailscale.com"}
	st.Refresh.AllowedHosts = []string{"derp1a.tailscale.com:443"}
	st.Refresh.AllowlistHash = "old"
	if err := state.NewStore(e.SandboxDir(st.ID)).Save(st); err != nil {
		t.Fatal(err)
	}
	out := captureShow(t, st.ID)
	if !strings.Contains(out, "refresh incomplete") || strings.Contains(out, "derp1a") {
		t.Fatal(out)
	}
	var view showView
	if err := json.Unmarshal([]byte(captureShow(t, st.ID, "--json")), &view); err != nil {
		t.Fatal(err)
	}
	if !view.PublisherPolicyPending || len(view.TailscaleRelays) > 0 || view.AllowedHosts.Applied != nil {
		t.Fatal("show reports pre-interruption grants as applied")
	}
}
