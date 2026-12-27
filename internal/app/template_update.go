package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"asb/internal/agents"
	"asb/internal/config"
	"asb/internal/state"
)

// TemplatesChanged compares only the local builds used by this pair. A fresh
// template VM name also catches a new base with unchanged cloud-init content.
// Older records have only a sandbox hash and a second-resolution creation time.
func TemplatesChanged(st *state.State, builds *state.BuildInfo) bool {
	if st.VMS == nil || builds == nil {
		return false
	}
	changed := func(ref state.VMRef, key, hash string) bool {
		b := builds.Get(key)
		if b == nil {
			return false
		}
		content := b.ContentHash
		otherVariant := key == state.ImageKeySandbox && b.AlternateContentHash != "" && b.Nested != st.Config.Nested
		if otherVariant {
			content = b.AlternateContentHash
		}
		if hash != "" && content != "" && hash != content {
			return true
		}
		if ref.BaseImageHash != "" && b.BaseImageHash != "" {
			if !strings.EqualFold(ref.BaseImageHash, b.BaseImageHash) {
				return true
			}
			// A different variant's disk name does not identify this clone.
			if otherVariant && hash != "" {
				return false
			}
		}
		// Switching the shared Ubuntu slot changes its name and build time
		// even though each variant still renders the same content.
		if !b.EquivalentSince.IsZero() {
			return !st.CreatedAt.IsZero() && b.EquivalentSince.Truncate(time.Second).After(st.CreatedAt)
		}
		if ref.Template != "" {
			return b.TemplateVmName != "" && ref.Template != b.TemplateVmName
		}
		return b.TemplateVmName != "" && !st.CreatedAt.IsZero() && b.BuiltAt.Truncate(time.Second).After(st.CreatedAt)
	}
	return changed(st.VMS.Sandbox, state.SandboxImageKeyFor(st.Config.Distro), st.Refresh.TemplateImageHash) ||
		changed(st.VMS.Gateway, state.ImageKeyGateway, "")
}

// TemplateUpdateInput uses the saved defaults and leaves HostPath nil. The
// workspace disk already contains the repositories, including guest-only edits.
func TemplateUpdateInput(env *Env, id string) (*CreateInput, error) {
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		return nil, err
	}
	builds, err := state.NewBuildInfoStore(env.StateRoot).Load()
	if err != nil {
		return nil, err
	}
	if st.ID != id || st.VMS == nil || st.VMS.Sandbox.Name == "" || st.VMS.Gateway.Name == "" ||
		(st.Status != state.StatusReady && !st.VMS.TemplateUpdatePending) {
		return nil, fmt.Errorf("sandbox %q is not ready for a template update", id)
	}
	if !st.VMS.TemplateUpdatePending && !TemplatesChanged(st, builds) {
		return nil, fmt.Errorf("no template change detected for %q", id)
	}
	if st.WorkspaceDisk == nil || st.WorkspaceDisk.Path != env.WorkspaceVHDX(id) {
		return nil, fmt.Errorf("cannot identify the workspace disk for %q", id)
	}
	if info, err := os.Stat(st.WorkspaceDisk.Path); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("workspace disk unavailable at %s", st.WorkspaceDisk.Path)
	}
	profile, err := config.Load(env.StateRoot, st.Config.ProfileName)
	if err != nil {
		return nil, err
	}
	if profile.Distro.ID != sandboxDistroID(st) {
		return nil, fmt.Errorf("profile %q now selects %s; restore %s before updating", profile.Name, profile.Distro.ID, sandboxDistroID(st))
	}
	if _, _, err := globalAgentPlan(env.StateRoot, profile.GlobalAgents); err != nil {
		return nil, err
	}
	ws := st.DefaultWorkspace()
	if ws == nil || ws.Agent == "" {
		return nil, fmt.Errorf("sandbox %q has no default workspace agent", id)
	}
	if _, _, err := agents.Load(env.StateRoot, ws.Agent); err != nil {
		return nil, err
	}
	// OAuth setup visits all previously provisioned agents, including
	// overrides in other workspaces that are no longer the default.
	for provider := range sandboxOAuthProviders(env.StateRoot, st) {
		if _, err := oauthHomes(env.StateRoot, st, provider); err != nil {
			return nil, fmt.Errorf("%s OAuth workspace setup: %w", provider, err)
		}
	}
	return &CreateInput{
		ID: id, Profile: profile, Agent: ws.Agent, Tailnet: st.Config.Tailnet,
		Nested: st.Config.Nested, DiagCapture: !st.Config.DisableDiagCapture,
		replace: st,
	}, nil
}

// replacePair runs after create has prepared the credentials, policy and
// clone inputs. A failed teardown must never fall through to provisioning.
func (o *CreateOrchestrator) replacePair(ctx context.Context, in *CreateInput, cx *cloneCtx) error {
	for _, path := range []string{cx.sandboxTemplate, cx.gatewayTemplate, o.Env.WorkspaceVHDX(in.ID)} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("required disk unavailable at %s", path)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pending, err := state.NewStore(o.Env.SandboxDir(in.ID)).BeginTemplateUpdate(in.replace)
	if err != nil {
		return err
	}
	o.Console.Info("Replacing the sandbox and gateway VMs, keeping the workspace disk")
	return DeleteSandbox(ctx, o.Env, in.ID, DeleteOptions{expected: pending})
}
