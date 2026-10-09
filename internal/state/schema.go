// Package state: the ~/.asb state model (ASB-SPEC §host-layout).
// Grouped schema v1: vms (replaced by recreate) vs config/workspaces/
// workspaceDisk/security (survive it). Null→empty guards on slices.
package state

import "time"

// Status values (persisted as names, §host-layout).
const (
	StatusProvisioning       = "Provisioning"
	StatusReady              = "Ready"
	StatusProvisioningFailed = "ProvisioningFailed"
)

// SchemaVersion is the persisted schema version.
const SchemaVersion = 1

// VMRef is one VM's name + ip.
type VMRef struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
}

// VMS holds the two VMs and their wiring — replaced by the delete→new
// recreate path.
type VMS struct {
	Sandbox   VMRef  `json:"sandbox"`
	Gateway   VMRef  `json:"gateway"`
	VSwitch   string `json:"vSwitch"`
	CIDROctet int    `json:"cidrOctet"` // 2..254
}

// Sizing is the APPLIED sandbox sizing (source of truth for resize/recreate).
type Sizing struct {
	CPUs               int64 `json:"cpus"`
	MemoryBytes        int64 `json:"memoryBytes"`
	DiskBytes          int64 `json:"diskBytes"`
	WorkspaceDiskBytes int64 `json:"workspaceDiskBytes"`
}

// Config is user intent at create/resize — survives the recreate path.
type Config struct {
	ProfileName     string `json:"profileName"`
	Sizing          Sizing `json:"sizing"`
	ConsolePassword string `json:"consolePassword"`
}

// WorkspaceDisk is the persistent data disk — survives (unless --delete-disk).
type WorkspaceDisk struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

// HostService is a profile-derived gateway-path service snapshot.
type HostService struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}

// Security is secret/CA material — survives the recreate path.
type Security struct {
	CAFingerprint  string          `json:"caFingerprint"`
	CAMaterialHash string          `json:"caMaterialHash"`
	SecretBindings []BindingRecord `json:"secretBindings"`
	SecretsHash    string          `json:"secretsHash"`
}

// Refresh holds warm-run gates — derived; updated by warm runs.
type Refresh struct {
	TemplateImageHash string `json:"templateImageHash"`
	GitIdentityHash   string `json:"gitIdentityHash"`
	// AllowlistHash gates the warm-run HTTP+DNS allowlist re-push (§11):
	// sha256 of the RENDERED includes (merged effective entries + host-service
	// hostnames + sandbox IP). Both includes derive from the SAME entry set,
	// so ONE hash gates the lockstep pair; empty = never pushed (create
	// stamped it before this field existed) → push once, then converge.
	AllowlistHash string `json:"allowlistHash,omitempty"`
}

// Workspace is one first-class workspace (default always exists).
type Workspace struct {
	Name      string    `json:"name"`
	InVmPath  string    `json:"inVmPath"`
	HostPath  *string   `json:"hostPath"` // nullable
	Agent     string    `json:"agent"`
	CreatedAt time.Time `json:"createdAt"`
	// AgentConfigHash gates the warm-run agent-config re-push (§11): the
	// canonical hash of the host-side agents/<agent>/config/* at push time —
	// a changed host config re-pushes on the next vm run (edit-and-run).
	AgentConfigHash string `json:"agentConfigHash,omitempty"`
	// AgentInstalledVM stamps the last successful agent install+health
	// (§11 step 6): the sandbox VM NAME at that moment. The warm-run agent
	// gate SKIPS install+health while this matches the live VM name (the
	// 5s SSH round-trip + 3s KVP IP probe per run bought nothing on a
	// healthy sandbox; a broken install surfaces at launch as
	// command-not-found, and `asb run --force-agent-install` re-verifies on
	// demand). Recreate invalidates it naturally: state survives delete→new
	// but the fresh clone gets a NEW VM suffix, so the stamp never matches.
	AgentInstalledVM string `json:"agentInstalledVM,omitempty"`
}

// Desktop parks the deferred §desktop fields.
type Desktop struct {
	Environment *string `json:"environment"` // "xfce" | "gnome"
	ToolingHash *string `json:"toolingHash"`
}

// State is the full sandbox state record (§host-layout schema v1).
type State struct {
	SchemaVersion int       `json:"schemaVersion"`
	ID            string    `json:"id"`
	Status        string    `json:"status"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`

	VMS           *VMS           `json:"vms,omitempty"`
	Config        Config         `json:"config"`
	WorkspaceDisk *WorkspaceDisk `json:"workspaceDisk,omitempty"`
	Security      Security       `json:"security"`
	HostServices  []HostService  `json:"hostServices"`
	Refresh       Refresh        `json:"refresh"`
	Workspaces    []Workspace    `json:"workspaces"`
	Desktop       Desktop        `json:"desktop"`
}

// WorkspaceByName returns the workspace or nil.
func (s *State) WorkspaceByName(name string) *Workspace {
	for i := range s.Workspaces {
		if s.Workspaces[i].Name == name {
			return &s.Workspaces[i]
		}
	}
	return nil
}

// DefaultWorkspace returns the default workspace (always present invariant).
func (s *State) DefaultWorkspace() *Workspace { return s.WorkspaceByName("default") }
