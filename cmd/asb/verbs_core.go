// Verb: new (create pipeline) + shared wiring.
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"asb/internal/agents"
	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/contract"
	"asb/internal/create"
	"asb/internal/guest"
	"asb/internal/state"
	"asb/internal/virt"
	"asb/internal/vmfactory"

	"github.com/spf13/cobra"
)

func verbNew(cmd *cobra.Command, args []string) int {
	return handleCreateCommand(contract.CreateCommand{
		ID:          flagString(cmd, "name"),
		Agent:       flagString(cmd, "agent"),
		Profile:     flagString(cmd, "profile"),
		Diagnostics: flagBoolOf(cmd, "diag-capture"),
		Nested:      flagBoolOf(cmd, "nested"),
		Resources:   resources(cmd),
		Directory:   hostPathOf(),
	})
}

func handleCreateCommand(req contract.CreateCommand) int {
	return createSandbox(ctxOf(), req, nil)
}

func createSandbox(ctx context.Context, req contract.CreateCommand, binding *state.TailnetBinding) int {
	c := env.Console

	// --profile and --agent REQUIRED (exit 2) — with the available
	// sets named in the error (discoverability).
	profileName := req.Profile
	agentName := req.Agent
	if profileName == "" || agentName == "" {
		avail, _ := config.List(env.StateRoot)
		agentAvail, _ := agents.List(env.StateRoot)
		c.WriteError("asb new requires --profile <name> and --agent <name> (available profiles: %s; agents: %s)",
			strings.Join(avail, ", "), strings.Join(agentAvail, ", "))
		return cli.ExitUsage
	}
	// id resolution + elevation + platform (preflight 1-2)
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb new requires VM-runtime administration privileges: run from an elevated shell OR join the VM runtime's admin group (windows: Hyper-V Administrators; linux: libvirt — then re-login). (Read-only verbs need no elevation.)")
		return cli.ExitNotElevated
	}
	name := req.ID
	id, err := cli.ResolveID(name)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	profile, err := config.Load(env.StateRoot, profileName)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if _, _, err := agents.Load(env.StateRoot, agentName); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	nested := req.Nested
	// templates step pre-work: build-if-changed (elevated)
	svc := env.VMRuntime()
	factory := newFactory(env, svc)
	factory.Nested = nested
	// A nested sandbox needs a template built WITH the nested toolchain. The
	// build-if-changed gate hashes the requested body, so a --nested create
	// against a lean template rebuilds it automatically (and a subsequent
	// plain create rebuilds back) — no manual `asb build --nested` step.
	if err := ensureTemplates(ctx, factory, env, profile.Distro.ID); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	hostPath := req.Directory
	var ident state.GitIdentity
	if binding == nil {
		ident = resolveGitIdentity(env, hostPath, c)
	}
	keyBytes := loadKey(env)
	orch := app.NewCreateOrchestrator(env, svc, factory, keyBytes, factoryPubkey(factory), env.Console, nil, nil)
	cpus := req.CPUs
	memory := req.Memory
	disk := req.Disk
	wsd := req.WorkspaceDisk
	diagCapture := req.Diagnostics
	// the create pipeline rides the task TUI on a tty (spinner + live
	// [step-id] lines); pipes keep the plain step lines.
	var st *state.State
	err = c.Task(fmt.Sprintf("Creating sandbox '%s'", id), func(t *cli.TaskHandle) error {
		st, err = orch.Run(ctx, &app.CreateInput{
			Tailnet:           binding,
			ID:                id,
			Profile:           profile,
			Agent:             agentName,
			CPUsFlag:          cpus,
			MemoryFlag:        memory,
			DiskFlag:          disk,
			WorkspaceDiskFlag: wsd,
			HostPath:          hostPath,
			GitIdentity:       create.GitIdentity{Name: ident.Name, Email: ident.Email},
			DiagCapture:       diagCapture,
			Nested:            nested,
		})
		return err
	})
	if err != nil {
		c.WriteError("create failed: %v", err)
		return cli.ExitFailure
	}
	if binding != nil {
		return cli.ExitOK
	}
	// IP-first banner: resolve the dial host through the (fresh) provider
	// snapshot - the VM is running, so the mgmt IP resolves; a miss renders
	// the DNS-name fallback instead of failing the just-finished create.
	printBanner(c, st, profileName, agentName, keyPathOf(env), app.SSHDialHost(env, st.VMS.Sandbox.Name))
	return cli.ExitOK
}

// ensureTemplates runs the template build-if-changed under the
// task TUI (spinner + progress for download/convert; plain lines otherwise),
// with the live guest channel wired for the ssh-wait/cloud-init/finalize
// sequence. Status lines route through Console.Info → the active task.
func ensureTemplates(ctx context.Context, factory *vmfactory.Builder, env *app.Env, distroID string) error {
	_, err := runTemplateTask(env, func() (map[string]string, error) {
		// Nested MUST ride the build options, not just factory.Nested:
		// TemplateHashes() (the build-if-changed gate) and Build() are separate
		// consumers, and only Build() expands {{ASB_NESTED_PKGS}}. Passing
		// BuildOptions{} here made `asb new --nested` hash the nested body but
		// BUILD the lean one, so the template lacked the toolchain while the
		// gate believed it was current.
		//
		// The profile's distro selects the sandbox template to build; the
		// gateway template is shared (Ubuntu) and built alongside it.
		return factory.BuildWithGuests(ctx, vmfactory.BuildOptions{
			Images: []string{vmfactory.SandboxImageKey(distroID), state.ImageKeyGateway},
			Nested: factory.Nested,
		}, &app.TemplateGuestDeps{Env: env})
	})
	return err
}

// runTemplateTask wraps a vmfactory build in the cli task UI. The builder's
// Status func (wired to Console.Info in newFactory) lands in the task view:
// percent lines drive the progress bar, everything else becomes a status
// line. Non-tty contexts print the same plain lines as the TTY path.
func runTemplateTask(env *app.Env, fn func() (map[string]string, error)) (map[string]string, error) {
	var hashes map[string]string
	err := env.Console.Task("Preparing template images", func(t *cli.TaskHandle) error {
		hs, ferr := fn()
		if ferr != nil {
			app.Logf("template build failed: %v", ferr)
		}
		hashes = hs
		return ferr
	})
	return hashes, err
}

// newFactory builds the vmfactory builder against this env's VM runtime
// provider (cmd passes env.VMRuntime(); no concrete backend type
// crosses here).
func newFactory(env *app.Env, svc virt.Provider) *vmfactory.Builder {
	paths, _ := guest.EnsureHostKey(env.StateRoot)
	pub, _ := guest.ReadHostPublicKey(paths)
	return &vmfactory.Builder{
		Hyperv: svc, GuestArch: app.GuestArch(),
		StateRoot:   env.StateRoot,
		DiskRoot:    env.DiskRoot,
		ArtifactsFS: app.Artifacts(),
		Version:     cli.Version(),
		HostPubkey:  pub,
		// The BUILD HOST's own egress proxy: the template VM has no gateway yet,
		// so on a proxy-only host (a nested build) its cloud-init cannot reach
		// apt/npm without this. "" on a host with direct egress.
		BuildProxy:   app.BuildHostProxy(),
		BuildProxyCA: app.BuildHostProxyCA(),
		Status: func(line string) {
			app.Logf("build: %s", line)
			env.Console.Info("%s", line)
		},
	}
}

func factoryPubkey(f *vmfactory.Builder) string { return f.HostPubkey }

// hostPathOf returns the cwd as a git repo dir when it is one (implicit
// source); nil otherwise.
func hostPathOf() *string {
	cwd, err := os.Getwd()
	if err != nil {
		return nil
	}
	if _, err := os.Stat(filepath.Join(cwd, ".git")); err == nil {
		return &cwd
	}
	return nil
}

// resolveGitIdentity: persisted → host git config →
// INTERACTIVE prompt on a TTY (persisted after answer) → generic fallback in
// non-tty contexts (e2e/CI create proceeds; the operator can persist
// ~/.asb/git-identity.json and a warm run re-applies).
func resolveGitIdentity(env *app.Env, hostPath *string, c *cli.Console) state.GitIdentity {
	if id, err := app.LoadGitIdentity(env.StateRoot); err == nil {
		return *id
	}
	if hostPath != nil {
		if name, email := probeGitConfig(*hostPath); name != "" && email != "" {
			id := state.GitIdentity{Name: name, Email: email}
			_ = app.SaveGitIdentity(env.StateRoot, &id)
			return id
		}
	}
	if name, email, ok := promptGitIdentity(); ok && name != "" && email != "" {
		id := state.GitIdentity{Name: name, Email: email}
		_ = app.SaveGitIdentity(env.StateRoot, &id)
		return id
	}
	return state.GitIdentity{Name: "asb", Email: "asb@agent-sbx.local"}
}

// promptGitIdentity reads name + email from the TTY (persisted after
// answer). ok=false when stdin is not
// a character device (piped/e2e) — the caller falls back.
func promptGitIdentity() (name, email string, ok bool) {
	fi, err := os.Stdin.Stat()
	if err != nil || (fi.Mode()&os.ModeCharDevice) == 0 {
		return "", "", false
	}
	c := cli.NewConsole()
	fmt.Fprintln(c.Out, "no git identity found — the sandbox's git commits need a name + email")
	fmt.Fprint(c.Out, "git user.name: ")
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return "", "", false
	}
	name = strings.TrimSpace(line)
	fmt.Fprint(c.Out, "git user.email: ")
	line, err = reader.ReadString('\n')
	if err != nil && line == "" {
		return "", "", false
	}
	email = strings.TrimSpace(line)
	return name, email, true
}

func probeGitConfig(dir string) (name, email string) {
	return app.ProbeGitConfig(dir)
}

// keyPathOf returns the CLI-managed key path for banner/ssh lines.
func keyPathOf(env *app.Env) string {
	return filepath.Join(env.StateRoot, "ssh", "id_ed25519")
}

// loadKey loads the CLI-managed host key bytes (nil when missing).
func loadKey(env *app.Env) []byte {
	paths, err := guest.EnsureHostKey(env.StateRoot)
	if err != nil {
		return nil
	}
	raw, _ := guest.LoadHostPrivateKey(paths)
	return raw
}

// printBanner renders the create completion banner (exact layout on
// plain output; lipgloss panel on a color tty). dialHost is the
// pre-resolved ssh dial target (mgmt IP; name fallback) for the ssh row.
func printBanner(c *cli.Console, st *state.State, profile, agent, keyPath, dialHost string) {
	if st == nil || st.VMS == nil {
		return
	}
	ws := st.DefaultWorkspace()
	hostLine := "-"
	if ws != nil && ws.HostPath != nil {
		hostLine = *ws.HostPath
	}
	next := []string{
		fmt.Sprintf("asb run %s            (launch the workspace agent)", st.ID),
		fmt.Sprintf("asb run %s -- -c      (forward args to the agent)", st.ID),
		fmt.Sprintf("asb code %s           (VS Code Remote-SSH)", st.ID),
	}
	c.Banner(cli.BannerData{
		ID:            st.ID,
		Profile:       profile,
		Agent:         wsAgent(ws, agent),
		SandboxVM:     st.VMS.Sandbox.Name,
		SandboxIP:     st.VMS.Sandbox.IP,
		GatewayVM:     st.VMS.Gateway.Name,
		GatewayIP:     st.VMS.Gateway.IP,
		WorkspacePath: "/data/workspace/default",
		HostPath:      hostLine,
		SSHUserHost:   strings.Join(guest.SSHDestination(dialHost), " "),
		SSHKeyPath:    keyPath,
		NextCmds:      next,
	})
}

func wsAgent(ws *state.Workspace, fallback string) string {
	if ws != nil && ws.Agent != "" {
		return ws.Agent
	}
	return fallback
}

// ctxOf returns the invocation context: Ctrl-C (SIGINT/SIGTERM) cancels it,
// so in-flight pwsh spawns and guest execs unwind instead of running to
// completion detached (a context.Background() ride would let an interrupted
// `asb new`/`sync` keep mutating the guest).
// signalCtx is armed once by root PersistentPreRunE (armSignals); before
// that (tests, meta commands) it stays a plain Background context.
func ctxOf() context.Context {
	return signalCtx
}

// signalCtx is the process-wide interrupt context, armed by root PersistentPreRunE.
var signalCtx = context.Background()

// armSignals wires SIGINT/SIGTERM into signalCtx (called once from
// PersistentPreRunE). The returned stop is INTENTIONALLY not deferred (root
// PersistentPreRunE leaks it): the ctx must live for the whole verb, past
// PersistentPreRunE's return — deferring there would cancel the context at
// pre-run end and kill every in-flight pwsh/guest exec.
func armSignals() context.CancelFunc {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	signalCtx = ctx
	return stop
}

func verbUpdateTemplate(cmd *cobra.Command, args []string) int {
	return handleUpdateTemplateCommand(contract.UpdateTemplateCommand{ID: idOf(args)})
}

func handleUpdateTemplateCommand(req contract.UpdateTemplateCommand) int {
	c := env.Console
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if !app.Elevated() {
		c.WriteError("Updating templates requires VM-runtime administration privileges")
		return cli.ExitNotElevated
	}
	unlock, err := app.LockWorkspaceChanges(env, id)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	defer unlock()
	in, err := app.TemplateUpdateInput(env, id)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	svc := env.VMRuntime()
	factory := newFactory(env, svc)
	factory.Nested = in.Nested
	key := loadKey(env)
	if len(key) == 0 || factory.HostPubkey == "" {
		c.WriteError("Cannot read the host SSH key")
		return cli.ExitFailure
	}
	if err := ensureTemplates(ctxOf(), factory, env, in.Profile.Distro.ID); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	ident := resolveGitIdentity(env, nil, c)
	in.GitIdentity = create.GitIdentity{Name: ident.Name, Email: ident.Email}
	orch := app.NewCreateOrchestrator(env, svc, factory, key, factoryPubkey(factory), c, nil, nil)
	err = c.Task(fmt.Sprintf("Updating sandbox '%s'", id), func(t *cli.TaskHandle) error {
		_, err := orch.Run(ctxOf(), in)
		return err
	})
	if err != nil {
		c.WriteError("Template update failed: %v", err)
		return cli.ExitFailure
	}
	c.Success("Sandbox '%s' is running on the updated templates", id)
	return cli.ExitOK
}
