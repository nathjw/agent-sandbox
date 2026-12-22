// Package contract defines the service operations shared by asb and desktop.
// The Go type identifies the operation. Desktop uses the corresponding kind
// discriminator to carry an operation across IPC.
//
//go:generate go run ./generate
package contract

import "asb/internal/configrepo"

type ListRequest struct{}
type WorkspaceListRequest Sandbox
type HostNATFixCommand struct{}
type HostNetResetCommand struct {
	Heavy bool `json:"heavy"`
}
type UpgradeCommand struct {
	Check bool `json:"check"`
}
type CatalogRequest struct{}
type VersionRequest struct{}
type HostDiagnosticsRequest struct{}
type DocumentsRequest struct{}
type PullConfigCommand struct{}
type RemoveConfigCommand struct{}
type EnsureRenewalCommand struct{}
type StopAllCommand struct{}
type ConfigureCommand struct {
	Repository string `json:"repository" validate:"repository"`
}
type PublishCommand = configrepo.Change
type MergeStatusRequest = configrepo.Published
type ApplyCommand struct {
	Repository string `json:"repository"`
	Base       string `json:"base" validate:"optionalRevision"`
}
type Sandbox struct {
	ID string `json:"id" validate:"sandboxId"`
}
type InspectRequest Sandbox
type ResourcesRequest Sandbox
type StatusRequest Sandbox
type SSHRequest Sandbox
type GatewaySSHRequest Sandbox
type GatewayDiagnosticsRequest Sandbox
type GatewayLogsRequest Sandbox
type GatewayShellCommand Sandbox
type CheckUpdatesRequest Sandbox
type StartCommand Sandbox
type StopCommand Sandbox
type UpdateTemplateCommand Sandbox
type MountCommand struct {
	Sandbox
	Drive     string `json:"drive,omitempty" desktop:"-"`
	Workspace string `json:"workspace,omitempty" desktop:"-"`
	Path      string `json:"path,omitempty" desktop:"-"`
}
type UnmountCommand MountCommand
type ApplyUpdatesCommand struct {
	Sandbox
	Plan string `json:"plan" validate:"plan"`
}
type DeleteCommand struct {
	Sandbox
	Forget     bool `json:"forget"`
	DeleteDisk bool `json:"deleteDisk"`
	Force      bool `json:"force,omitempty" desktop:"-"`
}
type Resources struct {
	CPUs          int64  `json:"cpus,omitempty,string" validate:"cpus"`
	Memory        string `json:"memory,omitempty" validate:"size"`
	Disk          string `json:"disk,omitempty" validate:"size"`
	WorkspaceDisk string `json:"workspaceDisk,omitempty" validate:"size"`
}
type ResizeCommand struct {
	Sandbox
	Resources
}
type CreateCommand struct {
	ID          string  `json:"id" validate:"visibleId"`
	Profile     string  `json:"profile" validate:"name"`
	Agent       string  `json:"agent" validate:"name"`
	Directory   *string `json:"directory" validate:"directory"`
	Nested      bool    `json:"nested"`
	Diagnostics bool    `json:"diagnostics"`
	Resources
}
type BuildCommand struct {
	Distro string `json:"distro,omitempty" validate:"distro"`
	Force  bool   `json:"force"`
	Nested bool   `json:"nested"`
	Images string `json:"images,omitempty" desktop:"-"`
}
type Workspace struct {
	Sandbox
	Workspace string `json:"workspace" validate:"name"`
}
type AddWorkspaceCommand struct {
	Workspace
	Directory *string `json:"directory" validate:"directory"`
	Agent     string  `json:"agent" validate:"name"`
}
type SetAgentCommand struct {
	Workspace
	Agent string `json:"agent" validate:"name"`
}
type RemoveWorkspaceCommand Workspace
type CodeCommand Workspace
type ShellCommand Workspace
type RunCommand struct {
	Workspace
	Agent string `json:"agent,omitempty" validate:"name"`
}
type ExecuteCommand struct {
	Workspace
	Command string `json:"command" validate:"shellCommand"`
	// The CLI also accepts a literal program and arguments after --.
	Argv []string `json:"argv,omitempty" desktop:"-"`
}
type SyncCommand struct {
	Workspace
	Force bool `json:"force,omitempty"`
	Full  bool `json:"full,omitempty" desktop:"-"`
}
type PushCommand SyncCommand
type PullCommand SyncCommand
type HarnessCommand struct {
	Sandbox
	Harness string `json:"harness" validate:"name"`
}
type AuthStatusRequest struct {
	Provider string `json:"provider,omitempty" validate:"provider"`
}
type LoginCommand struct {
	Provider string `json:"provider" validate:"provider"`
}
type LogoutCommand LoginCommand
type BindingsRequest struct {
	Scope string `json:"scope" validate:"sandboxId"`
}
type PushSecretsCommand BindingsRequest
type RemoveSecretCommand struct {
	Scope string `json:"scope" validate:"sandboxId"`
	Name  string `json:"name" validate:"secretName"`
}

// Secret values use a separate private input channel and never enter argv.
type StoreSecretCommand struct {
	Scope   string        `json:"scope" validate:"sandboxId"`
	Binding SecretBinding `json:"binding"`
}
type SecretBinding struct {
	Preset   string `json:"preset,omitempty" validate:"preset"`
	Name     string `json:"name,omitempty" validate:"secretName"`
	Host     string `json:"host,omitempty" validate:"host"`
	Header   string `json:"header,omitempty" validate:"header"`
	Scheme   string `json:"scheme,omitempty" validate:"scheme"`
	Username string `json:"username,omitempty" validate:"username"`
}
