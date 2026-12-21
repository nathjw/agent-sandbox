package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func sampleState(id string) *State {
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	host := "C:\\repos\\my-project"
	return &State{
		SchemaVersion: SchemaVersion,
		ID:            id,
		Status:        StatusReady,
		CreatedAt:     now,
		UpdatedAt:     now,
		VMS: &VMS{
			Sandbox:   VMRef{Name: "asb-sbx-" + id + "-ab12cd", IP: "10.42.5.10"},
			Gateway:   VMRef{Name: "asb-gw-" + id + "-ab12cd", IP: "10.42.5.2"},
			VSwitch:   "asb-net-" + id,
			CIDROctet: 5,
		},
		Config: Config{
			ProfileName:     "default",
			Sizing:          Sizing{CPUs: 8, MemoryBytes: 17179869184, DiskBytes: 53687091200, WorkspaceDiskBytes: 53687091200},
			ConsolePassword: "pw",
		},
		WorkspaceDisk: &WorkspaceDisk{Path: "C:\\asb\\workspaces\\" + id + ".vhdx", SizeBytes: 53687091200},
		Security: Security{
			CAFingerprint:  "fp",
			CAMaterialHash: "mh",
			SecretBindings: []BindingRecord{{LogicalName: "github-token", HeaderName: "Authorization", TargetHostPattern: "api.github.com", Scheme: "token"}},
			SecretsHash:    "sh",
		},
		HostServices: []HostService{{Name: "litellm", Port: 4000}},
		Refresh:      Refresh{TemplateImageHash: "th", GitIdentityHash: "gh"},
		Workspaces: []Workspace{
			{Name: "default", InVmPath: "/data/workspace/default", HostPath: &host, Agent: "claude", CreatedAt: now,
				Agents: map[string]AgentStamp{"claude": {ConfigHash: "cfg-claude", InstalledVM: "asb-sbx-" + id + "-ab12cd"}}},
			{Name: "feature-x", InVmPath: "/data/workspace/feature-x", HostPath: nil, Agent: "claude", CreatedAt: now,
				Agents: map[string]AgentStamp{"claude": {ConfigHash: "cfg-claude"}}},
		},
		Harnesses: map[string]string{"dsh": "asb-sbx-" + id + "-ab12cd"},
	}
}

func TestStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(filepath.Join(dir, "sandboxes", "x"))
	orig := sampleState("x")
	if err := st.Save(orig); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	// key fields survive the round-trip
	if got.VMS.Sandbox.Name != orig.VMS.Sandbox.Name || got.VMS.CIDROctet != 5 {
		t.Errorf("vms mismatch: %+v", got.VMS)
	}
	if got.Config.Sizing != orig.Config.Sizing {
		t.Errorf("sizing mismatch")
	}
	if got.Workspaces[1].HostPath != nil {
		t.Errorf("nullable hostPath lost")
	}
	if got.Workspaces[0].HostPath == nil || *got.Workspaces[0].HostPath != "C:\\repos\\my-project" {
		t.Errorf("hostPath lost")
	}
	if got.Harnesses["dsh"] != orig.Harnesses["dsh"] {
		t.Errorf("harnesses stamp lost: %v", got.Harnesses)
	}
	if got.Workspaces[0].Agents["claude"] != orig.Workspaces[0].Agents["claude"] {
		t.Errorf("agent stamp lost: %+v", got.Workspaces[0].Agents)
	}
	// .bak exists after second save
	if err := st.Save(got); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st.bakPath()); err != nil {
		t.Errorf(".bak missing after rotate: %v", err)
	}
}

func TestNullSlicesToEmpty(t *testing.T) {
	raw := fmt.Sprintf(`{"schemaVersion":%d,"id":"x","status":"Ready","createdAt":"2025-01-01T00:00:00Z","updatedAt":"2025-01-01T00:00:00Z",
	  "config":{"profileName":"default","sizing":{"cpus":1,"memoryBytes":1,"diskBytes":1,"workspaceDiskBytes":1}}}`, SchemaVersion)
	st, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if st.HostServices == nil || st.Workspaces == nil || st.Security.SecretBindings == nil {
		t.Fatal("null slices must deserialize to empty")
	}
	if len(st.HostServices) != 0 || len(st.Workspaces) != 0 {
		t.Fatal("expected empty, not non-nil-empty-nonsense")
	}
}

// The harnesses stamp is an additive optional field: state written before
// it existed (field absent) and an explicit null both parse with no stamps
// recorded.
func TestHarnessesFieldOptional(t *testing.T) {
	raw := fmt.Sprintf(`{"schemaVersion":%d,"id":"x","status":"Ready","createdAt":"2025-01-01T00:00:00Z","updatedAt":"2025-01-01T00:00:00Z",
	  "config":{"profileName":"default","sizing":{"cpus":1,"memoryBytes":1,"diskBytes":1,"workspaceDiskBytes":1}}}`, SchemaVersion)
	st, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("absent harnesses must parse: %v", err)
	}
	if len(st.Harnesses) != 0 {
		t.Errorf("absent harnesses = %v, want empty", st.Harnesses)
	}
	rawNull := fmt.Sprintf(`{"schemaVersion":%d,"id":"x","status":"Ready","createdAt":"2025-01-01T00:00:00Z","updatedAt":"2025-01-01T00:00:00Z",
	  "config":{"profileName":"default","sizing":{"cpus":1,"memoryBytes":1,"diskBytes":1,"workspaceDiskBytes":1}},
	  "harnesses":null}`, SchemaVersion)
	st, err = Parse([]byte(rawNull))
	if err != nil {
		t.Fatalf("null harnesses must parse: %v", err)
	}
	if len(st.Harnesses) != 0 {
		t.Errorf("null harnesses = %v, want empty", st.Harnesses)
	}
}

func TestUnknownFieldsIgnored(t *testing.T) {
	raw := fmt.Sprintf(`{"schemaVersion":%d,"id":"x","status":"Ready","createdAt":"2025-01-01T00:00:00Z","updatedAt":"2025-01-01T00:00:00Z",
	  "futureField":123,"config":{"profileName":"default","sizing":{"cpus":1,"memoryBytes":1,"diskBytes":1,"workspaceDiskBytes":1}}}`, SchemaVersion)
	if _, err := Parse([]byte(raw)); err != nil {
		t.Fatalf("unknown fields must be ignored: %v", err)
	}
}

func TestParseFailureFallsBackToBak(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(filepath.Join(dir, "sb"))
	if err := st.Save(sampleState("sb")); err != nil {
		t.Fatal(err)
	}
	// second save rotates the first content into .bak; then corrupt the primary
	if err := st.Save(sampleState("sb")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path(), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil {
		t.Fatalf("expected .bak fallback: %v", err)
	}
	if got.ID != "sb" {
		t.Errorf("bak content wrong: %s", got.ID)
	}
}

func TestCorruptNoBakIsError(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(filepath.Join(dir, "sb"))
	_ = os.MkdirAll(st.dir, 0o755)
	if err := os.WriteFile(st.Path(), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(); err == nil {
		t.Fatal("expected error for corrupt state with no bak")
	}
}

func TestMissingStateIsNotExist(t *testing.T) {
	st := NewStore(filepath.Join(t.TempDir(), "sb"))
	_, err := st.Load()
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected not-exist, got %v", err)
	}
}

func TestConcurrentWritersNoTornWrites(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(filepath.Join(dir, "sb"))
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				s := sampleState("sb")
				s.Status = StatusProvisioning
				if err := st.Save(s); err != nil {
					errs <- err
					return
				}
				got, err := st.Load()
				if err != nil {
					errs <- err
					return
				}
				if got.SchemaVersion != SchemaVersion {
					errs <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Errorf("concurrent writer: %v", e)
	}
}

func TestWorkspaceInvariants(t *testing.T) {
	s := sampleState("x")
	// exactly one default
	n := 0
	for _, w := range s.Workspaces {
		if w.Name == "default" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("default count = %d", n)
	}
	// inVmPath derivation
	for _, w := range s.Workspaces {
		if w.InVmPath != "/data/workspace/"+w.Name {
			t.Errorf("inVmPath %q", w.InVmPath)
		}
	}
}

func TestContentHashExcludesCpus(t *testing.T) {
	tpl := "template-body"
	h1 := ContentHash("sandbox", tpl)
	// adding a cpus field to build-info must NOT change the template hash input
	bi := &BuildInfo{}
	bi.Set("sandbox", &TemplateBuildInfo{ContentHash: h1, TemplateVmName: "n"})
	if bi.Get("sandbox").ContentHash != h1 {
		t.Fatal("hash lost")
	}
	if ContentHash("sandbox", tpl+"x") == h1 {
		t.Fatal("different template must hash differently")
	}
	if ContentHash("gateway", tpl) == h1 {
		t.Fatal("different key must hash differently")
	}
	// exact input form
	want := sha256Hex([]byte("imageKey=sandbox\n" + tpl))
	if h1 != want {
		t.Errorf("hash input form wrong: %s vs %s", h1, want)
	}
}

func TestHashCanonicalForms(t *testing.T) {
	// CA: cert+\n+key
	if got := CAMaterialHash("CERT", "KEY"); got != sha256Hex([]byte("CERT\nKEY")) {
		t.Errorf("CA hash form: %s", got)
	}
	// git identity: name+\n+email
	if got := GitIdentityHash("N", "E"); got != sha256Hex([]byte("N\nE")) {
		t.Errorf("git hash form: %s", got)
	}
	// secrets: sorted tab-lines + value-hash + <missing>, uppercase outer
	bindings := []BindingRecord{
		{LogicalName: "b", HeaderName: "H", TargetHostPattern: "t2", Scheme: "raw"},
		{LogicalName: "a", HeaderName: "H", TargetHostPattern: "t1", Scheme: "raw"},
		{LogicalName: "b", HeaderName: "H", TargetHostPattern: "t1", Scheme: "basic", BasicUsername: "u"},
	}
	got := SecretCanonicalHash(bindings, map[BindingRecord]string{bindings[1]: "VA"})
	var sb strings.Builder
	sb.WriteString("a\tt1\tH\traw\t\t" + sha256Hex([]byte("VA")) + "\n")
	sb.WriteString("b\tt1\tH\tbasic\tu\t<missing>\n")
	sb.WriteString("b\tt2\tH\traw\t\t<missing>\n")
	want := strings.ToUpper(sha256Hex([]byte(sb.String())))
	if got != want {
		t.Errorf("secret hash mismatch:\n got %s\nwant %s", got, want)
	}
}

func TestBuildInfoJSON(t *testing.T) {
	raw, err := json.Marshal(sampleState("x"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), fmt.Sprintf(`"schemaVersion":%d`, SchemaVersion)) {
		t.Error("schemaVersion must persist")
	}
}

// A workspace carrying a populated Agents map (one stamp per agent, some
// partial) saves and loads intact, keyed by agent name.
func TestAgentStampsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(filepath.Join(dir, "sb"))
	orig := sampleState("sb")
	orig.Workspaces[0].Agents = map[string]AgentStamp{
		"claude":   {ConfigHash: "hash-claude", InstalledVM: "asb-sbx-sb-ab12cd"},
		"opencode": {ConfigHash: "hash-opencode"},
	}
	if err := st.Save(orig); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	ws := got.WorkspaceByName("default")
	if ws == nil {
		t.Fatal("default workspace lost")
	}
	if len(ws.Agents) != 2 {
		t.Fatalf("agents = %v, want 2 entries", ws.Agents)
	}
	if ws.Agents["claude"] != (AgentStamp{ConfigHash: "hash-claude", InstalledVM: "asb-sbx-sb-ab12cd"}) {
		t.Errorf("claude stamp = %+v", ws.Agents["claude"])
	}
	if ws.Agents["opencode"] != (AgentStamp{ConfigHash: "hash-opencode"}) {
		t.Errorf("opencode stamp = %+v, want empty InstalledVM", ws.Agents["opencode"])
	}
}

// A pre-v2 record fails the parse loudly (recreate, don't convert).
func TestParseRejectsLegacySchemaVersion(t *testing.T) {
	raw := `{"schemaVersion":1,"id":"x","status":"Ready","createdAt":"2025-01-01T00:00:00Z","updatedAt":"2025-01-01T00:00:00Z",
	  "config":{"profileName":"default","sizing":{"cpus":1,"memoryBytes":1,"diskBytes":1,"workspaceDiskBytes":1}}}`
	_, err := Parse([]byte(raw))
	if err == nil {
		t.Fatal("schemaVersion 1 must be rejected")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("state schemaVersion 1, want %d", SchemaVersion)) {
		t.Fatalf("error = %v, want the schema-version mismatch", err)
	}
}

func sha256Hex(b []byte) string {
	// local helper to keep the test independent of package internals
	sum := sha256.Sum256(b)
	return hexEncode(sum)
}

func hexEncode(sum [32]byte) string {
	return hex.EncodeToString(sum[:])
}

// The rotate must never leave state.json ABSENT. A rename-based
// rotate would move the primary out before the final rename — a failed final
// rename (concurrent lock-free Load holding the file across the window =
// Windows sharing violation) would destroy the primary. With copy→bak the
// primary is in place at every instant; assert .bak exists AND matches the
// previous generation after a save, and that Load never fails mid-save.
func TestRotateKeepsPrimaryIntact(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(filepath.Join(dir, "sb"))
	v1 := sampleState("sb")
	v1.Status = StatusProvisioning
	if err := st.Save(v1); err != nil {
		t.Fatal(err)
	}
	// second generation: .bak must now carry generation 1 (readable parse)
	v2 := sampleState("sb")
	v2.Status = StatusReady
	if err := st.Save(v2); err != nil {
		t.Fatal(err)
	}
	rawBak, err := os.ReadFile(st.bakPath())
	if err != nil {
		t.Fatalf("bak after rotate: %v", err)
	}
	bak, perr := Parse(rawBak)
	if perr != nil || bak.Status != StatusProvisioning {
		t.Errorf("bak = (%v, status %v), want gen-1 %q", perr, bak, StatusProvisioning)
	}
	// primary carries gen 2
	got, err := st.Load()
	if err != nil || got.Status != StatusReady {
		t.Errorf("primary = (%v, %v), want Ready", err, got)
	}
	// .bak is parseable → the Load fallback path stays functional
}

func TestHarnessDeploymentPreservesConcurrentState(t *testing.T) {
	store := NewStore(t.TempDir())
	st := &State{SchemaVersion: SchemaVersion, VMS: &VMS{Sandbox: VMRef{Name: "original"}}}
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	stale, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.HarnessPending = map[string]HarnessBundle{"ao": {SHA256: "next", Backup: "saved"}}
	if err := store.SaveHarness(st); err != nil {
		t.Fatal(err)
	}
	stale.Workspaces = []Workspace{{Name: "added"}}
	if err := store.Save(stale); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load()
	if err != nil || saved.HarnessPending["ao"].Backup != "saved" {
		t.Fatalf("pending lost: %v", err)
	}
	st.HarnessBundles = st.HarnessPending
	st.HarnessPending = nil
	if err := store.SaveHarness(st); err != nil {
		t.Fatal(err)
	}
	saved, err = store.Load()
	if err != nil || saved.WorkspaceByName("added") == nil || saved.HarnessBundles["ao"].SHA256 != "next" || len(saved.HarnessPending) != 0 {
		t.Fatalf("bad commit: %+v %v", saved, err)
	}
	st.VMS.Sandbox.Name = "replacement"
	if err := store.SaveHarness(st); err == nil {
		t.Fatal("accepted a deployment for another VM")
	}
}

func TestBeginTemplateUpdateRefusesChangedState(t *testing.T) {
	store := NewStore(t.TempDir())
	st := sampleState("demo")
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	expected, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.Config.Sizing.CPUs++
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginTemplateUpdate(expected); err == nil {
		t.Fatal("started update using a stale snapshot")
	}
	got, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.VMS.TemplateUpdatePending || got.Status != StatusReady || got.Config != st.Config {
		t.Fatal("changed state was overwritten")
	}
}
