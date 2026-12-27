// Package state: the ~/.asb state model.
// Grouped schema v2: vms (replaced by recreate) vs config/workspaces/
// workspaceDisk/security (survive it). Null→empty guards on slices and maps.
package state

import (
	"strings"
	"time"
)

// Status values (persisted as names).
const (
	StatusProvisioning       = "Provisioning"
	StatusReady              = "Ready"
	StatusProvisioningFailed = "ProvisioningFailed"
)

// SchemaVersion is the persisted schema version.
const SchemaVersion = 2

// VMRef is one VM's name + ip.
type VMRef struct {
	Template      string `json:"template,omitempty"`
	BaseImageHash string `json:"baseImageHash,omitempty"`
	Name          string `json:"name"`
	IP            string `json:"ip"`
}

// VMS holds the two VMs and their wiring — replaced wholesale on the
// delete→new recreate path.
type VMS struct {
	PublisherHostKey      string `json:"publisherHostKey,omitempty"`
	TemplateUpdatePending bool   `json:"templateUpdatePending,omitempty"`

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

// TailnetBinding binds a retained node to the authenticated AO host chosen
// during creation. Neither a reused port nor a config pull can retarget it.
type TailnetBinding struct {
	Harness  string `json:"harness"`
	Hostname string `json:"hostname"`
	HostID   string `json:"hostId"`
}

// Config is user intent at create/resize — survives the recreate path.
type Config struct {
	Tailnet     *TailnetBinding `json:"tailnet,omitempty"`
	ProfileName string          `json:"profileName"`
	// Distro is the sandbox guest distribution this sandbox was created with
	// (distro id: "ubuntu", "kali"). A later profile change never rewrites it:
	// existing sandboxes keep their template, only new/recreated ones move.
	Distro          string `json:"distro,omitempty"`
	Sizing          Sizing `json:"sizing"`
	ConsolePassword string `json:"consolePassword"`
	// Nested records the --nested capability request. It survives
	// delete→new (like the rest of Config) so a recreate keeps the nested
	// virtualization setting instead of silently downgrading the sandbox.
	Nested             bool `json:"nested,omitempty"`
	DisableDiagCapture bool `json:"disableDiagCapture,omitempty"`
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

// DirectRule is a profile-derived direct-egress snapshot: one (ip, port)
// pair the sandbox may reach WITHOUT the proxy (the non-HTTP surface - SSH
// and friends). The hypervisor ACL on the sandbox's private NIC admits
// exactly these pairs; the persisted set is the warm-run re-apply baseline.
type DirectRule struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
}

// WebSocketGrant is a profile-derived opt-in wss grant snapshot: one exact
// host/port/path endpoint the sandbox may Upgrade to WebSocket. It is the
// audit view (`asb show`); the allowlist hash, not this snapshot, gates the
// warm-run include re-push.
type WebSocketGrant struct {
	Host         string   `json:"host"`
	Port         int      `json:"port"`
	PathPrefix   string   `json:"pathPrefix"`
	Subprotocols []string `json:"subprotocols,omitempty"`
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
	// PublisherPolicyRevision advances before every deployment, including
	// a repair. A completed deployment invalidates earlier idle snapshots.
	PublisherPolicyRevision uint64 `json:"publisherPolicyRevision,omitempty"`
	// PublisherPolicyPending spans the first gateway swap through the
	// final successful warm refresh, including the removal of all relays.
	PublisherPolicyPending bool   `json:"publisherPolicyPending,omitempty"`
	TemplateImageHash      string `json:"templateImageHash"`
	GitIdentityHash        string `json:"gitIdentityHash"`
	// AllowlistHash gates the warm-run HTTP+DNS allowlist re-push: sha256 of
	// the RENDERED includes — the HTTP include (merged effective entries +
	// host-service hostnames + the opt-in WebSocket grant section) and the DNS
	// include rendered from the same entry set. Both derive from one policy,
	// so ONE hash gates the lockstep pair; empty = not yet pushed → push
	// once, then converge. A grant change changes the HTTP render and
	// therefore the hash, so it re-pushes on the next warm run.
	AllowlistHash string `json:"allowlistHash,omitempty"`
	// AllowedHosts records the entries behind the last successful HTTP + DNS
	// refresh. Keep [] distinct from null (no snapshot on older records).
	AllowedHosts []string `json:"allowedHosts"`
	// GlobalAgentsHash gates the warm-run global-agent config re-push:
	// sha256 of the profile's CLI→agent mapping plus every referenced agent
	// definition's config hash. A changed mapping or agent config re-seeds
	// the CLI default locations on the next warm run.
	GlobalAgentsHash string `json:"globalAgentsHash,omitempty"`
	// OAuthConfigHash records the deployed public login shape and managed homes.
	OAuthConfigHash string `json:"oauthConfigHash,omitempty"`
}

// AgentStamp records one agent's provisioning state within a workspace.
type AgentStamp struct {
	// ConfigHash gates the warm-run agent-config re-push: the canonical
	// hash of the host-side agents/<agent>/config/* at push time - a
	// changed host config re-pushes on the next vm run (edit-and-run).
	ConfigHash string `json:"configHash,omitempty"`
	// InstalledVM stamps the last successful agent install+health run:
	// the sandbox VM NAME at that moment. The warm-run agent gate SKIPS
	// install+health while this matches the live VM name (the 5s SSH
	// round-trip + 3s KVP IP probe per run bought nothing on a healthy
	// sandbox; a broken install surfaces at launch as command-not-found,
	// and `asb run --force-agent-install` re-verifies on demand).
	// Recreate invalidates it naturally: state survives delete→new but
	// the fresh clone gets a NEW VM suffix, so the stamp never matches.
	InstalledVM string `json:"installedVM,omitempty"`
}

// Workspace is one first-class workspace (default always exists).
type Workspace struct {
	Name string `json:"name"`
	// InVmPath is the workspace's repo dir inside the guest.
	InVmPath string  `json:"inVmPath"`
	HostPath *string `json:"hostPath"` // nullable
	// Agent is the workspace's DEFAULT agent: the one a plain `asb run`
	// launches when nothing overrides it.
	Agent     string    `json:"agent"`
	CreatedAt time.Time `json:"createdAt"`
	// Agents records every agent provisioned for this workspace (the
	// default included), keyed by agent name; the per-agent provisioning
	// stamps ride on it (see AgentStamp).
	Agents map[string]AgentStamp `json:"agents"`
}

// Stamp returns the agent's provisioning stamp (the zero value when the
// agent was never provisioned — a nil Agents map reads as no stamps).
func (w *Workspace) Stamp(agent string) AgentStamp {
	if w.Agents == nil {
		return AgentStamp{}
	}
	return w.Agents[agent]
}

// SetStamp records the agent's provisioning stamp, initializing the map on
// first write.
func (w *Workspace) SetStamp(agent string, s AgentStamp) {
	if w.Agents == nil {
		w.Agents = map[string]AgentStamp{}
	}
	w.Agents[agent] = s
}

// AgentHomePath is one agent's home INSIDE the guest:
// /data/.config/workspace/<name>/agent-home/<agent>. Per-agent homes keep
// agents' seed files (settings.json is not agent-exclusive) and persistent
// state (opencode-state/ etc.) from colliding. It lives on the workspace
// disk (survives the delete→new recreate) but OUTSIDE the synced repo tree
// — agent state must never sit inside the checkout the sync merge writes
// over (a stray agent-home/ in a host repo would be clobbered by the
// cp -a merge).
func (w Workspace) AgentHomePath(agent string) string {
	return w.AgentHomeRoot() + "/" + agent
}

// AgentHomeRoot is the parent dir holding every per-agent home for this
// workspace: /data/.config/workspace/<name>/agent-home.
func (w Workspace) AgentHomeRoot() string {
	return "/data/.config/workspace/" + w.Name + "/agent-home"
}

// AgentHomeForWorkspacePath derives the per-agent home for a workspace path
// whose name is not at hand yet (provision-time flows build the record
// after the seed) — the workspace NAME is the path basename.
func AgentHomeForWorkspacePath(inVmPath, agent string) string {
	return "/data/.config/workspace/" + PathBasename(inVmPath) + "/agent-home/" + agent
}

// PathBasename is the last path segment of a POSIX path ("": when the path
// ends in a slash it is trimmed first).
func PathBasename(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// Desktop holds the deferred desktop fields.
type Desktop struct {
	Environment *string `json:"environment"` // "xfce" | "gnome"
	ToolingHash *string `json:"toolingHash"`
}

// State is the full sandbox state record (schema v2).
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
	// DirectRules is the applied direct-egress set (profile `directAllow`):
	// the warm-run pre-check compares the resolved profile against it and
	// re-applies the firewall on a delta. Empty = proxy-only posture.
	DirectRules []DirectRule `json:"directRules"`
	// WebSocketGrants is the applied opt-in wss grant set (profile
	// `webSocketAllow`): the auditable view of which endpoints may Upgrade.
	// Stamped at create/adopt and refreshed alongside a successful warm-run
	// allowlist push, so it tracks the policy actually pushed. Empty = no
	// WebSocket upgrades (omitted from the file so an unused feature leaves
	// existing records unchanged).
	WebSocketGrants []WebSocketGrant `json:"webSocketGrants,omitempty"`
	TailscaleRelays []string         `json:"tailscaleRelays,omitempty"`
	Refresh         Refresh          `json:"refresh"`
	Workspaces      []Workspace      `json:"workspaces"`
	// Harnesses stamps installed global harnesses: harness name → the sandbox VM
	// NAME at the successful install+health moment. Mirrors the per-agent
	// install stamp (Workspace.Agents): the load flow skips reinstall while the
	// stamp matches the live VM name, and a recreate invalidates it naturally
	// (the fresh clone gets a NEW VM suffix).
	Harnesses      map[string]string        `json:"harnesses,omitempty"`
	HarnessPending map[string]HarnessBundle `json:"harnessPending,omitempty"`
	HarnessBundles map[string]HarnessBundle `json:"harnessBundles,omitempty"`
	Desktop        Desktop                  `json:"desktop"`
}

// HarnessRelease pins verified GitHub bytes independently of the moving policy.
type HarnessRelease struct {
	Repository   string `json:"repository"`
	Target       string `json:"target"`
	Tag          string `json:"tag"`
	SourceCommit string `json:"sourceCommit"`
	SourceDate   string `json:"sourceDate"`
	Schema       string `json:"schema"`
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size"`
}

// A nil Release on an installed bundle denotes a pinned local build.
type HarnessBundle struct {
	// UpdateMode records the unit that passed verification. An exact
	// release still has a release receipt while its daemon is pinned.
	UpdateMode            string          `json:"updateMode,omitempty"`
	HostID                string          `json:"hostId,omitempty"`
	ExecutableSHA256      string          `json:"executableSHA256,omitempty"`
	Release               *HarnessRelease `json:"release,omitempty"`
	PreviousRelease       *HarnessRelease `json:"previousRelease,omitempty"`
	Backup                string          `json:"backup,omitempty"`
	SHA256                string          `json:"sha256"`
	Archive               string          `json:"archive"`
	Current               string          `json:"current"`
	Previous              string          `json:"previous,omitempty"`
	PreviousArchive       string          `json:"previousArchive,omitempty"`
	PreviousSHA256        string          `json:"previousSHA256,omitempty"`
	Compatibility         string          `json:"compatibility,omitempty"`
	PreviousCompatibility string          `json:"previousCompatibility,omitempty"`

	// A legacy predecessor may exist only in the guest, without an archive digest.
	PreviousExecutableSHA256 string `json:"previousExecutableSHA256,omitempty"`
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
