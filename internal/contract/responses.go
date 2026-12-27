package contract

import (
	"time"

	"asb/internal/configrepo"
	"asb/internal/state"
)

type CompletionResponse struct {
	OK bool `json:"ok" validate:"success"`
}
type FailureResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type TerminalResponse struct {
	Launched bool `json:"launched" validate:"success"`
}
type VersionResponse struct {
	Version string `json:"version"`
}
type RenewalResponse struct {
	Running bool `json:"running"`
}
type AuthStatusResponse struct {
	Providers []ProviderStatus `json:"providers"`
	Renewal   *RenewalStatus   `json:"renewal,omitempty"`
}
type ProviderStatus struct {
	Provider      string `json:"provider" validate:"provider"`
	Configured    bool   `json:"configured"`
	AccessExpires string `json:"accessExpires,omitempty" validate:"timestamp"`
	LoginEnds     string `json:"loginEnds,omitempty" validate:"timestamp"`
}
type RenewalStatus struct {
	Running  bool   `json:"running"`
	Stopping bool   `json:"stopping"`
	PID      int    `json:"pid"`
	Build    string `json:"build,omitempty"`
	Error    string `json:"error,omitempty"`
}
type SSHResponse struct {
	Configuration string `json:"configuration,omitempty"`
	Command       string `json:"command"`
}
type ExecuteResponse struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exitCode"`
}
type DiagnosticsResponse struct {
	Output string `json:"output"`
}
type StatusResponse struct {
	VMs      []VMStatus `json:"vms"`
	Checks   []Check    `json:"checks"`
	Warnings []string   `json:"warnings"`
}
type VMStatus struct {
	Role  string `json:"role"`
	Name  string `json:"name"`
	State string `json:"state"`
}
type Check struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}
type GatewayLogResponse struct {
	Line    string   `json:"line"`
	Traffic *Traffic `json:"traffic,omitempty"`
}
type Traffic struct {
	Timestamp   float64 `json:"timestamp"`
	Client      string  `json:"client"`
	Result      string  `json:"result"`
	Bytes       string  `json:"bytes"`
	Method      string  `json:"method"`
	Destination string  `json:"destination"`
	Denied      bool    `json:"denied"`
	Success     bool    `json:"success"`
}
type HarnessResponse struct {
	URL        string `json:"url" validate:"shortText"`
	Credential string `json:"credential" validate:"shortText"`
	GuestPort  int    `json:"guestPort" validate:"port"`
}
type DocumentsResponse = configrepo.Documents
type PublishedResponse = configrepo.Published
type RefreshResult struct {
	ID     string `json:"id"`
	Status string `json:"status" validate:"refreshStatus"`
	Error  string `json:"error,omitempty"`
}
type ApplyResponse struct {
	Commit    string          `json:"commit" validate:"revision"`
	Sandboxes []RefreshResult `json:"sandboxes"`
}
type CatalogResponse struct {
	Repository     *configrepo.Config `json:"repository"`
	DefaultSizing  state.Sizing       `json:"defaultSizing"`
	Profiles       []string           `json:"profiles"`
	ProfileDistros map[string]string  `json:"profileDistros"`
	BuiltDistros   []string           `json:"builtDistros"`
	BaseImages     []BaseImage        `json:"baseImages,omitempty"`
	Agents         []string           `json:"agents"`
	Harnesses      []string           `json:"harnesses"`
}
type ListResponse struct {
	Sandboxes []ListEntry `json:"sandboxes"`
}
type WorkspaceListResponse struct {
	Workspaces []ListWorkspace `json:"workspaces" nullable:"true"`
}
type BindingsResponse struct {
	Scope     string   `json:"scope"`
	Effective bool     `json:"effective"`
	Secrets   []Secret `json:"secrets"`
}
type SoftwareResponse struct {
	Plan  string        `json:"plan" validate:"plan"`
	Tools []SoftwareRow `json:"tools"`
}

type ListEntry struct {
	TemplatesChanged      bool `json:"templatesChanged,omitempty"`
	TemplateUpdatePending bool `json:"templateUpdatePending,omitempty"`

	ID           string              `json:"id"`
	Status       string              `json:"status"`
	VMs          map[string]string   `json:"vms"`
	IPs          map[string]string   `json:"ips"`
	Profile      string              `json:"profile"`
	Distro       string              `json:"distro"`
	Network      string              `json:"network"`
	Workspaces   []ListWorkspace     `json:"workspaces" nullable:"true"`
	HostServices []state.HostService `json:"hostServices" nullable:"true"`
	// DirectRules is the applied direct-egress set (non-proxy ip:port pairs);
	// empty = proxy-only posture.
	DirectRules []state.DirectRule `json:"directRules"`
	Sizing      state.Sizing       `json:"sizing"`
}

type ListWorkspace struct {
	Name     string  `json:"name"`
	HostPath *string `json:"hostPath"`
	// Agent is the workspace's DEFAULT agent (what a plain `asb run` rides).
	Agent string `json:"agent"`
	// Agents is the full provisioned set (the default included), sorted.
	Agents []string `json:"agents" nullable:"true"`
}

// DiskAllocation counts blocks belonging to each VM image, excluding shared base images.
type DiskAllocation struct {
	System    *int64 `json:"system,omitempty"`
	Workspace *int64 `json:"workspace,omitempty"`
	Gateway   *int64 `json:"gateway,omitempty"`
}

type ResourcesResponse struct {
	ID        string         `json:"id"`
	DiskRoot  string         `json:"diskRoot"`
	Host      *StorageUsage  `json:"host,omitempty"`
	Allocated DiskAllocation `json:"allocated"`
	Sandbox   VMResources    `json:"sandbox"`
	Gateway   VMResources    `json:"gateway"`
}

type VMResources struct {
	State string      `json:"state"`
	Error string      `json:"error,omitempty"`
	Usage *GuestUsage `json:"usage,omitempty"`
}

type GuestUsage struct {
	CPUPercent    float64       `json:"cpuPercent"`
	CPUs          int           `json:"cpus"`
	Load          float64       `json:"load"`
	UptimeSeconds int64         `json:"uptimeSeconds"`
	Memory        StorageUsage  `json:"memory"`
	System        StorageUsage  `json:"system"`
	Workspace     *StorageUsage `json:"workspace,omitempty"`
}

type StorageUsage struct {
	Total     int64 `json:"total"`
	Used      int64 `json:"used"`
	Available int64 `json:"available"`
}

type InspectResponse struct {
	Allocated              *DiskAllocation `json:"allocated,omitempty"`
	TemplatesChanged       bool            `json:"templatesChanged,omitempty"`
	TemplateUpdatePending  bool            `json:"templateUpdatePending,omitempty"`
	SecretsUnavailable     bool            `json:"secretsUnavailable,omitempty"`
	SecretsExcluded        bool            `json:"secretsExcluded,omitempty"`
	PublisherPolicyPending bool            `json:"publisherPolicyPending,omitempty"`

	ID              string                 `json:"id"`
	Status          string                 `json:"status"`
	CreatedAt       time.Time              `json:"createdAt"`
	UpdatedAt       time.Time              `json:"updatedAt"`
	Profile         string                 `json:"profile"`
	Distro          string                 `json:"distro"`
	Agent           string                 `json:"agent"`
	Nested          bool                   `json:"nested"`
	AllowedHosts    ShowAllowedHosts       `json:"allowedHosts"`
	Network         ShowNetwork            `json:"network"`
	VMs             ShowVMs                `json:"vms"`
	Sizing          state.Sizing           `json:"sizing"`
	WorkspaceDisk   *ShowWorkspaceDisk     `json:"workspaceDisk,omitempty"`
	CAFingerprint   string                 `json:"caFingerprint"`
	Secrets         []string               `json:"secrets"`
	Workspaces      []ListWorkspace        `json:"workspaces"`
	HostServices    []state.HostService    `json:"hostServices"`
	DirectRules     []state.DirectRule     `json:"directRules"`
	WebSocketGrants []state.WebSocketGrant `json:"webSocketGrants"`
	TailscaleRelays []string               `json:"tailscaleRelays,omitempty"`
	Harnesses       []string               `json:"harnesses"`
}

type ShowAllowedHosts struct {
	Applied []string `json:"applied" nullable:"true"`
	Profile []string `json:"profile" nullable:"true"`
}

type ShowNetwork struct {
	Subnet string `json:"subnet"`
	Switch string `json:"switch"`
	Egress string `json:"egress"`
}

type ShowVMs struct {
	Sandbox ShowVM `json:"sandbox"`
	Gateway ShowVM `json:"gateway"`
}

type ShowVM struct {
	Name  string `json:"name"`
	IP    string `json:"ip"`
	State string `json:"state"`
}

type ShowWorkspaceDisk struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

type BaseImage struct {
	Role     string                   `json:"role" validate:"role"`
	Distro   string                   `json:"distro"`
	Name     string                   `json:"name"`
	Build    *state.TemplateBuildInfo `json:"build,omitempty"`
	Upstream *state.RemoteImageInfo   `json:"upstream,omitempty"`
}

type Binding struct {
	TargetHostPattern string `json:"targetHostPattern"`
	TargetPort        int    `json:"targetPort,omitempty"`
	HeaderName        string `json:"headerName"`
	Scheme            string `json:"scheme"`
	BasicUsername     string `json:"basicUsername,omitempty"`
	GitHubOwner       string `json:"githubOwner,omitempty"`
	Source            string `json:"source,omitempty"`
}

type Secret struct {
	LogicalName string    `json:"logicalName"`
	Bindings    []Binding `json:"bindings"`
}

type SoftwareRow struct {
	Name      string `json:"name"`
	Installed string `json:"installed"`
	Available string `json:"available"`
	Source    string `json:"source"`
	Pin       string `json:"pin"`
	Busy      string `json:"busy"`
	Restart   string `json:"restart"`
	Action    string `json:"action"`
	Ready     bool   `json:"ready"`
	Error     string `json:"error,omitempty"`
	Result    string `json:"result,omitempty"`
}
