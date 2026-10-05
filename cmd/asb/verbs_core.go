package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"asb/internal/agents"
	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/firstrun"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/hyperv"
	"asb/internal/network"
	"asb/internal/secrets"
	"asb/internal/state"
	"asb/internal/vmfactory"
)

// ---- shared wiring ----

// newFlow wires the concrete services for one invocation.
func newFlow(env *app.Env) *app.CreateOrchestrator {
	paths, err := guest.EnsureHostKey(env.StateRoot)
	if err != nil {
		return nil
	}
	key, _ := guest.LoadHostPrivateKey(paths)
	pub, _ := guest.ReadHostPublicKey(paths)
	svc := env.NewHyperVService()
	factory := &vmfactory.Builder{
		Hyperv:       svc,
		StateRoot:    env.StateRoot,
		ArtifactsFS:  app.Artifacts(),
		Version:      cli.Version(),
		SSHKey:       nil, // wired when template build runs (needs live guest)
		HostPubkey:   pub,
		BaseVhdxPath: baseVhdxPath(env),
		Status:       func(line string) { env.Console.Info("%s", line) },
	}
	_ = factory
	return app.NewCreateOrchestrator(env, svc, factory, key, pub, env.Console, nil, nil)
}

func baseVhdxPath(env *app.Env) string {
	return filepath.Join(env.StateRoot, "base", vmfactory.BaseImageName)
}

// ---- vm new (§10) ----

func verbNew(env *app.Env, args []string) int {
	c := env.Console
	pos, flags, flagSet := splitFlags(args)
	// §10: the id comes ONLY from --name — a stray positional is silently
	// dropped otherwise and the cwd basename silently used instead (F-26).
	if len(pos) > 0 {
		c.WriteError("vm new takes no positional id (use --name <id>)")
		return cli.ExitUsage
	}
	// §10: --profile and --agent REQUIRED (exit 2); -w NOT allowed (exit 2)
	profileName := flagOrEmpty(flags, "profile")
	agentName := flagOrEmpty(flags, "agent")
	if profileName == "" || agentName == "" {
		avail, _ := config.List(env.StateRoot)
		agentAvail, _ := agents.List(env.StateRoot)
		c.WriteError("asb vm new requires --profile <name> and --agent <name> (available profiles: %s; agents: %s)",
			strings.Join(avail, ", "), strings.Join(agentAvail, ", "))
		return cli.ExitUsage
	}
	if hasFlag(flagSet, "w") {
		c.WriteError("-w is not allowed on vm new (create always provisions the default workspace)")
		return cli.ExitUsage
	}
	// id resolution + elevation + platform (§10 preflight 1-2)
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb vm new requires Hyper-V administration privileges: run from an elevated shell OR add your user to the Hyper-V Administrators group (then re-login). (Read-only verbs need no elevation.)")
		return cli.ExitNotElevated
	}
	id, err := cli.ResolveID(flagOrEmpty(flags, "name"))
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
	// templates step pre-work: build-if-changed (elevated; §10 step templates)
	svc := env.NewHyperVService()
	factory := newFactory(env, svc)
	if err := ensureTemplates(ctxOf(), factory, env); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	hostPath := hostPathOf()
	ident := resolveGitIdentity(env, hostPath, c)
	keyBytes := loadKey(env)
	orch := app.NewCreateOrchestrator(env, svc, factory, keyBytes, factoryPubkey(factory), env.Console, nil, nil)
	st, err := orch.Run(ctxOf(), &app.CreateInput{
		ID:                id,
		Profile:           profile,
		Agent:             agentName,
		CPUsFlag:          parseI64(flagOrEmpty(flags, "cpus")),
		MemoryFlag:        flagOrEmpty(flags, "memory"),
		DiskFlag:          flagOrEmpty(flags, "disk"),
		WorkspaceDiskFlag: flagOrEmpty(flags, "workspace-disk"),
		HostPath:          hostPath,
		GitIdentity:       create.GitIdentity{Name: ident.Name, Email: ident.Email},
	})
	if err != nil {
		c.WriteError("create failed: %v", err)
		return cli.ExitFailure
	}
	printBanner(c, st, profileName, agentName, keyPathOf(env))
	return cli.ExitOK
}

// ensureTemplates runs the template build-if-changed (§vm-factory) with the
// live guest channel wired for the ssh-wait/cloud-init/finalize sequence.
func ensureTemplates(ctx context.Context, factory *vmfactory.Builder, env *app.Env) error {
	_, err := factory.BuildWithGuests(ctx, vmfactory.BuildOptions{}, &app.TemplateGuestDeps{Env: env})
	return err
}

func newFactory(env *app.Env, svc *hyperv.Service) *vmfactory.Builder {
	paths, _ := guest.EnsureHostKey(env.StateRoot)
	pub, _ := guest.ReadHostPublicKey(paths)
	return &vmfactory.Builder{
		Hyperv:       svc,
		StateRoot:    env.StateRoot,
		ArtifactsFS:  app.Artifacts(),
		Version:      cli.Version(),
		HostPubkey:   pub,
		BaseVhdxPath: baseVhdxPath(env),
		Status:       func(line string) { env.Console.Info("%s", line) },
	}
}

func factoryPubkey(f *vmfactory.Builder) string { return f.HostPubkey }

func parseI64(s string) int64 {
	var n int64
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0
		}
		n = n*10 + int64(ch-'0')
	}
	return n
}

// hostPathOf returns the cwd as a git repo dir when it is one (§12 implicit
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

// resolveGitIdentity (§10 preflight 5): persisted → host git config →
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

// promptGitIdentity reads name + email from the TTY (§10 preflight 5:
// "interactive prompt (persisted after answer)"). ok=false when stdin is not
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

// printBanner renders the create completion banner (§23 exact layout).
func printBanner(c *cli.Console, st *state.State, profile, agent, keyPath string) {
	if st == nil || st.VMS == nil {
		return
	}
	ws := st.DefaultWorkspace()
	hostLine := "-"
	if ws != nil && ws.HostPath != nil {
		hostLine = *ws.HostPath
	}
	fmt.Fprintf(c.Out, "\nSandbox '%s' is ready.\n\n", st.ID)
	fmt.Fprintf(c.Out, "  sandbox VM   %s   %s   %s\n", st.VMS.Sandbox.Name, st.VMS.Sandbox.IP, "Running")
	fmt.Fprintf(c.Out, "  gateway VM   %s    %s   %s\n", st.VMS.Gateway.Name, st.VMS.Gateway.IP, "Running")
	fmt.Fprintf(c.Out, "  profile      %s\n", profile)
	fmt.Fprintf(c.Out, "  workspace    default → /data/workspace/default  (agent: %s)\n", wsAgent(ws, agent))
	fmt.Fprintf(c.Out, "               host: %s\n", hostLine)
	fmt.Fprintf(c.Out, "  ssh          %s\n", guest.SSHOneLiner(keyPath, st.VMS.Sandbox.Name))
	fmt.Fprintf(c.Out, "  next         asb vm run %s            (launch the workspace agent)\n", st.ID)
	fmt.Fprintf(c.Out, "               asb vm run %s -- -c      (forward args to the agent)\n", st.ID)
	fmt.Fprintf(c.Out, "               asb vm code %s           (VS Code Remote-SSH)\n", st.ID)
}

func wsAgent(ws *state.Workspace, fallback string) string {
	if ws != nil && ws.Agent != "" {
		return ws.Agent
	}
	return fallback
}

// ctxOf returns a fresh context (verbs are one-shot).
func ctxOf() context.Context { return context.Background() }

var _ = firstrun.Ensure
var _ = gateway.GenerateCA
var _ = network.AllocateOctet
var _ = secrets.NewStore
var _ = json.Marshal
var _ = strings.TrimSpace
