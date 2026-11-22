package app

import (
	"context"
	"fmt"
	"time"

	"asb/internal/artifacts"
	"asb/internal/guest"
	"asb/internal/sandbox"
)

// SandboxAdapter implements create.SandboxDeps against the sandbox VM.
type SandboxAdapter struct {
	Guest     *GuestAdapter
	GatewayIP string
	CertPEM   string // the generated per-sandbox CA cert (wired at create)
	// StateRoot is the host state root (agent definitions live under
	// <stateRoot>/agents); wired for the profile global-agent push.
	StateRoot string
}

// Pusher impl for sandbox.Configurator backed by the GuestAdapter.
type adapterPusher struct{ g *GuestAdapter }

func (a adapterPusher) PushText(ctx context.Context, content []byte, finalPath, mode, owner string) error {
	return a.g.pushText(ctx, content, finalPath, mode, owner)
}
func (a adapterPusher) Exec(ctx context.Context, argv []string, _ timeoutAlias) (int, string, string, error) {
	return a.g.execRoot(ctx, argv, 120*time.Second)
}
func (a adapterPusher) PushScript(ctx context.Context, scriptName string, args ...string) (int, string, string, error) {
	return a.g.pushScript(ctx, scriptName, args...)
}

// timeoutAlias matches sandbox.Configurator's duration alias.
type timeoutAlias = int64

// Configurator returns the sandbox.Configurator bound to this VM.
func (s *SandboxAdapter) Configurator() *sandbox.Configurator {
	return &sandbox.Configurator{GatewayIP: s.GatewayIP, Guest: adapterPusher{g: s.Guest}}
}

// PushProxyEnvFiles applies the sandbox proxy env configuration.
func (s *SandboxAdapter) PushProxyEnvFiles(ctx context.Context) error {
	return s.Configurator().Apply(ctx)
}

// PushGitHubHelper installs the owner-aware gh shim at /usr/local/bin/gh.
// It only ever handles public `asb-gh-*` placeholders; the real PATs stay in
// the gateway's 0600 secret include.
func (s *SandboxAdapter) PushGitHubHelper(ctx context.Context) error {
	body, err := artifacts.Script("scripts/guest/asb-gh-wrapper.py")
	if err != nil {
		return fmt.Errorf("github helper: %w", err)
	}
	if err := s.Guest.pushText(ctx, []byte(body), "/usr/local/bin/gh", "0755", "root:root"); err != nil {
		return fmt.Errorf("push github helper: %w", err)
	}
	return nil
}

// PushCAAndTrust pushes the CA cert and adds host trust.
func (s *SandboxAdapter) PushCAAndTrust(ctx context.Context) error {
	return s.Configurator().ApplyCATrust(ctx, s.CertPEM)
}

// ApplyGitIdentity applies git config as agent (POSIX
// single-quoted values, never unescaped).
func (s *SandboxAdapter) ApplyGitIdentity(ctx context.Context, name, email string) error {
	body := fmt.Sprintf("git config --global user.name %s && git config --global user.email %s",
		guest.POSIXSingleQuote(name), guest.POSIXSingleQuote(email))
	exit, _, stderr, err := s.Guest.execRoot(ctx,
		guest.RootBashScriptInvocation("git-identity",
			"sudo -u agent bash -lc "+guest.POSIXSingleQuote(body)), 30*time.Second)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("git identity apply exit %d: %s", exit, stderr)
	}
	return nil
}

// PrepDisks prepares the guest disks.
func (s *SandboxAdapter) PrepDisks(ctx context.Context) error {
	return s.Configurator().PrepDisks(ctx)
}

// EnsureWorkspaceDir: the empty-workspace creator (the repo path gets
// its dir from the bundle clone; without a repo nothing else mkdirs it).
func (s *SandboxAdapter) EnsureWorkspaceDir(ctx context.Context, inVmPath string) error {
	return s.Configurator().EnsureWorkspaceDir(ctx, inVmPath)
}

// PushGlobalAgents seeds the profile's CLI→agent global configs into the CLI
// default locations and returns the gate hash ("" for an empty mapping).
func (s *SandboxAdapter) PushGlobalAgents(ctx context.Context, mapping map[string]string) (string, error) {
	if len(mapping) == 0 {
		return "", nil
	}
	return pushGlobalAgents(ctx, s.Guest, s.StateRoot, mapping)
}

// ConfigureDiagCapture resolves the sandbox's diagnostic-collector switch
// (the collector + timer are baked by the template): ENABLED=1 arms the
// timer now; ENABLED=0 makes every capture a no-op. Both write the same
// bounded conf file, so the switch is a single source of truth.
func (s *SandboxAdapter) ConfigureDiagCapture(ctx context.Context, enabled bool) error {
	val := "0"
	if enabled {
		val = "1"
	}
	body := "# asb guest diagnostic capture (per-sandbox switch).\n" +
		"# ENABLED=0: the timer still ticks; the script exits immediately.\n" +
		"ENABLED=" + val + "\n" +
		"DIR=/data/logs/diag\n" +
		"KEEP=144\n"
	if err := s.Guest.pushText(ctx, []byte(body), "/etc/asb/diag.conf", "0644", "root:root"); err != nil {
		return err
	}
	verb := "disable"
	if enabled {
		verb = "enable"
	}
	exit, _, stderr, err := s.Guest.execRoot(ctx,
		guest.RootBashScriptInvocation("diag-capture",
			"sudo systemctl "+verb+" --now asb-diag-capture.timer"), 30*time.Second)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("diag-capture %s exit %d: %s", verb, exit, stderr)
	}
	return nil
}
