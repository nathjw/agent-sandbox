// Verbs: asb secret add/list/remove (credential store + gateway injection
// bindings).
//
// SCOPE MODEL: a secret lives in exactly one scope — `global` (every sandbox)
// or a sandbox id (that sandbox only). The effective set for a sandbox is
// {global bindings} overlaid by {sandbox bindings} per
// (logicalName, targetHostPattern, headerName) triple, and the VALUE lookup is
// sandbox-first — so a locally stored preset overrides the global one.
//
// Preset forms (`claude`, `gh`):
//
//	asb secret add gh                 → the CURRENT sandbox (cwd basename)
//	asb secret add global gh          → the global scope
//	asb secret add <id> gh            → that sandbox
package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/contract"
	"asb/internal/gateway"
	"asb/internal/secrets"
	"asb/internal/state"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

// ---- asb secret ----

func verbSecretAdd(cmd *cobra.Command, args []string) int {
	c := env.Console
	f := cmd.Flags()
	if len(args) == 0 {
		c.WriteError("usage: asb secret add gh | gh:<owner> | claude | add global|id gh[:owner] | add <scope> <name> --host <h> [--port <n>] [--header <h>] [--scheme <s>] [--username <u>] | add <scope> <name> --service <name>")
		return cli.ExitUsage
	}
	// A gh:<owner> preset with an invalid owner must fail loudly here, not
	// fall through to the generic form and be treated as a scope/name pair.
	for _, a := range args {
		if _, isOwner, err := secrets.ParseGitHubOwnerPreset(a); isOwner && err != nil {
			c.WriteError("%v", err)
			return cli.ExitUsage
		}
	}
	// Preset forms: the preset name alone targets the CURRENT sandbox; a
	// scope token before it targets that scope (global or a sandbox id).
	// A --host/--service flag means the caller wants the generic form, so a
	// preset-named logical stays literal (custom secret named "gh").
	host, _ := f.GetString("host")
	svcName, _ := f.GetString("service")
	if host == "" && svcName == "" {
		if name := args[0]; len(args) == 1 && isPreset(name) {
			scope, ok := localScope(c)
			if !ok {
				return cli.ExitFailure
			}
			return handleStoreSecretCommand(contract.StoreSecretCommand{Scope: scope, Binding: contract.SecretBinding{Preset: name}}, 0, "")
		}
		if len(args) == 2 && isPreset(args[1]) {
			scope := scopeToken(args[0])
			if err := secrets.ValidateScope(scope); err != nil {
				c.WriteError("%v", err)
				return cli.ExitUsage
			}
			return handleStoreSecretCommand(contract.StoreSecretCommand{Scope: scope, Binding: contract.SecretBinding{Preset: args[1]}}, 0, "")
		}
	}
	// generic form: add <scope> <name> --host/--service
	if len(args) < 2 {
		c.WriteError("usage: asb secret add <scope> <name> --host <h> [--port <n>] [--header <h>] [--scheme <s>] [--username <u>] | add <scope> <name> --service <name>")
		return cli.ExitUsage
	}
	port, _ := f.GetInt("port")
	return handleStoreSecretCommand(contract.StoreSecretCommand{
		Scope: args[0],
		Binding: contract.SecretBinding{Name: args[1],
			Host:     host,
			Header:   flagString(cmd, "header"),
			Scheme:   flagString(cmd, "scheme"),
			Username: flagString(cmd, "username")},
	}, port, svcName)
}

func handleStoreSecretCommand(req contract.StoreSecretCommand, port int, svcName string) int {
	c := env.Console
	store := secrets.NewStore(env.StateRoot)
	scope, logical, host := req.Scope, req.Binding.Name, req.Binding.Host
	if req.Binding.Preset != "" {
		return addPreset(c, store, scope, req.Binding.Preset)
	}
	// Fail early with a good CLI error (the store would reject these too —
	// the scope becomes <stateRoot>/secrets/<scope> and the name the blob
	// filename; a hostile one is a filesystem-write primitive).
	if err := secrets.ValidateScope(scope); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	if err := secrets.ValidateLogicalName(logical); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	if host == "" && svcName == "" {
		c.WriteError("--host or --service is required (or use the claude/gh presets)")
		return cli.ExitUsage
	}

	if svcName != "" {
		// Resolve the profile-declared service → host.agent-sbx.internal:<port>.
		// The scope IS the sandbox id; its profile's ports.json owns the port.
		if port == 0 {
			st, err := state.NewStore(env.SandboxDir(scope)).Load()
			if err != nil {
				c.WriteError("cannot resolve --service: no state for sandbox '%s': %v", scope, err)
				return cli.ExitFailure
			}
			profile, err := config.Load(env.StateRoot, st.Config.ProfileName)
			if err != nil {
				c.WriteError("cannot resolve --service: %v", err)
				return cli.ExitFailure
			}
			for _, s := range profile.HostServices {
				if s.Name == svcName {
					port = s.Port
					break
				}
			}
			if port == 0 {
				c.WriteError("service '%s' not declared in profile '%s' hostServices", svcName, st.Config.ProfileName)
				return cli.ExitUsage
			}
		}
		host = gateway.HostServicesHostname
	}
	// The target rides UNQUOTED into `acl … dstdomain <target>` —
	// the same injection vector as the header name, so validate through the
	// allowlist entry parser (hostname charset; no spaces/quotes/newlines
	// can reach the config). A `host:port` pattern splits into the bare host
	// + TargetPort (a port in dstdomain never matches — e2e-verified).
	// Wildcards are NOT supported for bindings: the render
	// emits a bare-host dstdomain.
	entry, perr := config.ParseAllowEntry(host)
	if perr != nil {
		c.WriteError("invalid --host %q: %v", host, perr)
		return cli.ExitUsage
	}
	if entry.Wild {
		c.WriteError("invalid --host %q: secret bindings are exact-host only (wildcards are not supported)", host)
		return cli.ExitUsage
	}
	if entry.Port != 0 {
		if port != 0 && port != entry.Port {
			c.WriteError("--port %d conflicts with the port carried in --host %q", port, host)
			return cli.ExitUsage
		}
		port = entry.Port
	}
	host = entry.Host
	header := req.Binding.Header
	if header == "" {
		header = "Authorization"
	}
	// The header name rides UNQUOTED into the Squid include —
	// reject anything outside the RFC 7230 token charset at ingest.
	if !gateway.ValidHeaderToken(header) {
		c.WriteError("invalid --header %q: must be an HTTP header name (RFC 7230 token: letters, digits, -._!#$%%&'*+^`|~)", header)
		return cli.ExitUsage
	}
	scheme := req.Binding.Scheme
	if scheme == "" {
		scheme = "bearer"
	}
	username := req.Binding.Username
	binding := state.BindingRecord{
		LogicalName: logical, HeaderName: header,
		TargetHostPattern: host, TargetPort: port, Scheme: scheme,
		BasicUsername: username,
	}
	value, err := readSecretValue()
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	if err := store.Set(scope, logical, secrets.NewSecret(value), []state.BindingRecord{binding}); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("secret '%s' stored in %s (takes effect on next run/new)", logical, describeScope(scope))
	return cli.ExitOK
}

// isPreset reports whether name is a built-in preset.
func isPreset(name string) bool {
	_, _, ok := secrets.PresetFor(name)
	return ok
}

// addPreset stores a preset's value + bindings in one scope.
func addPreset(c *cli.Console, store *secrets.Store, scope, preset string) int {
	logical, bindings, ok := secrets.PresetFor(preset)
	if !ok {
		c.WriteError("unknown preset %q", preset)
		return cli.ExitUsage
	}
	value, err := readSecretValue()
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	if err := store.Set(scope, logical, secrets.NewSecret(value), bindings); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if scope == secrets.GlobalScope {
		c.Success("secret '%s' stored globally (every sandbox uses it unless a sandbox overrides it)", logical)
	} else {
		c.Success("secret '%s' stored for sandbox '%s' (overrides the global secret for this sandbox)", logical, scope)
	}
	return cli.ExitOK
}

// localScope resolves the current sandbox id (cwd basename) and requires a
// state record — a typo'd cwd must not silently create an orphan secret scope.
func localScope(c *cli.Console) (string, bool) {
	id, err := cli.ResolveID("")
	if err != nil {
		c.WriteError("%v (or pass the scope explicitly: asb secret add <id> <preset> | add global <preset>)", err)
		return "", false
	}
	if !state.NewStore(env.SandboxDir(id)).Exists() {
		c.WriteError("no sandbox state for '%s': run from the sandbox's directory, pass its id (asb secret add %s <preset>), or store globally (asb secret add global <preset>)", id, id)
		return "", false
	}
	return id, true
}

func describeScope(scope string) string {
	if scope == secrets.GlobalScope {
		return "the global scope (every sandbox)"
	}
	return "sandbox '" + scope + "'"
}

// ---- asb secret list / remove ----

func verbSecretList(cmd *cobra.Command, args []string) int {
	c := env.Console
	scope, effective, err := listScope(args)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	return handleBindingsRequest(contract.BindingsRequest{Scope: scope}, effective, flagBoolOf(cmd, "json"))
}

func handleBindingsRequest(req contract.BindingsRequest, effective, asJSON bool) int {
	c := env.Console
	store := secrets.NewStore(env.StateRoot)
	scope := req.Scope
	var err error
	var bindings []state.BindingRecord
	sources := map[string]string{}
	if effective {
		bindings, sources, err = store.EffectiveBindings(scope)
	} else {
		bindings, err = store.List(scope)
	}
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if asJSON {
		type jsonBinding = contract.Binding
		type jsonSecret = contract.Secret
		out := contract.BindingsResponse{Scope: displayScope(scope, effective), Effective: effective}
		// pointers SLICE: build the full list first, then store the deref'd
		// values — appending *js before Bindings is filled produced
		// `bindings: null` for every secret (the e2e
		// secrets suite's binding-metadata assertion catches it).
		order := []*jsonSecret{}
		seen := map[string]*jsonSecret{}
		for _, b := range bindings {
			js, ok := seen[b.LogicalName]
			if !ok {
				js = &jsonSecret{LogicalName: b.LogicalName}
				seen[b.LogicalName] = js
				order = append(order, js)
			}
			src := ""
			if effective {
				src = sources[secrets.BindingKey(b)]
			}
			js.Bindings = append(js.Bindings, jsonBinding{
				TargetHostPattern: b.TargetHostPattern, TargetPort: b.TargetPort, HeaderName: b.HeaderName,
				Scheme: b.Scheme, BasicUsername: b.BasicUsername, GitHubOwner: b.GitHubOwner, Source: src,
			})
		}
		secretList := make([]jsonSecret, 0, len(order))
		for _, js := range order {
			secretList = append(secretList, *js)
		}
		out.Secrets = secretList
		respond(out)
		return cli.ExitOK
	}
	byLogical := map[string][]state.BindingRecord{}
	names := make([]string, 0)
	for _, b := range bindings {
		if _, ok := byLogical[b.LogicalName]; !ok {
			names = append(names, b.LogicalName)
		}
		byLogical[b.LogicalName] = append(byLogical[b.LogicalName], b)
	}
	sort.Strings(names)
	if len(names) == 0 {
		if effective {
			c.WriteLine("no secrets apply to sandbox '%s' (global + local are both empty)", scope)
		} else {
			c.WriteLine("no secrets in %s", describeScope(scope))
		}
		return cli.ExitOK
	}
	for _, name := range names {
		bs := byLogical[name]
		c.WriteLine("%s (%d bindings)", name, len(bs))
		for _, b := range bs {
			suffix := ""
			if effective {
				suffix = " (" + sources[secrets.BindingKey(b)] + ")"
			}
			owner := ""
			if b.GitHubOwner != "" {
				owner = " owner=" + b.GitHubOwner
			}
			c.WriteLine("  %s → %s [%s]%s%s", b.HeaderName, b.TargetHostPattern, b.Scheme, owner, suffix)
		}
	}
	return cli.ExitOK
}

// listScope resolves the view: no positional = the EFFECTIVE view for the
// current sandbox when one exists (global overlaid by local), else the global
// scope. "global" = global only; a sandbox id = that sandbox's effective view.
func listScope(args []string) (scope string, effective bool, err error) {
	if len(args) == 0 {
		if id, rerr := cli.ResolveID(""); rerr == nil && state.NewStore(env.SandboxDir(id)).Exists() {
			return id, true, nil
		}
		return secrets.GlobalScope, false, nil
	}
	token := args[0]
	if token == "global" {
		return secrets.GlobalScope, false, nil
	}
	if err := secrets.ValidateScope(token); err != nil {
		return "", false, err
	}
	if !state.NewStore(env.SandboxDir(token)).Exists() {
		return "", false, fmt.Errorf("no sandbox state for '%s' (list global for the global scope)", token)
	}
	return token, true, nil
}

// displayScope is the JSON scope label (the resolved sandbox id for the
// effective view, "global" for the global-only view).
func displayScope(scope string, effective bool) string {
	if effective {
		return scope
	}
	return "global"
}

func verbSecretRemove(cmd *cobra.Command, args []string) int {
	c := env.Console
	// A gh:<owner> preset with an invalid owner must fail loudly (same rule
	// as add), not be treated as a generic scope/name pair.
	for _, a := range args {
		if _, isOwner, err := secrets.ParseGitHubOwnerPreset(a); isOwner && err != nil {
			c.WriteError("%v", err)
			return cli.ExitUsage
		}
	}
	var scope, name string
	switch len(args) {
	case 1:
		// `remove gh` → the current sandbox's local preset
		if !isPreset(args[0]) {
			c.WriteError("usage: asb secret remove gh|claude | remove global gh|claude | remove <scope> <name>")
			return cli.ExitUsage
		}
		s, ok := localScope(c)
		if !ok {
			return cli.ExitFailure
		}
		scope, name = s, args[0]
	case 2:
		scope, name = scopeToken(args[0]), args[1]
	default:
		c.WriteError("usage: asb secret remove gh|claude | remove global gh|claude | remove <scope> <name>")
		return cli.ExitUsage
	}
	// same guards as add: a hostile scope/name is a delete primitive
	if err := secrets.ValidateScope(scope); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	// A preset token names the preset's logical secret (its store key), so
	// `remove gh` removes github-token rather than a secret literally named
	// "gh".
	if logical, _, ok := secrets.PresetFor(name); ok && !flagBoolOf(cmd, "literal") {
		name = logical
	}
	if err := secrets.ValidateLogicalName(name); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	return handleRemoveSecretCommand(contract.RemoveSecretCommand{Scope: scope, Name: name})
}

func handleRemoveSecretCommand(req contract.RemoveSecretCommand) int {
	c := env.Console
	store := secrets.NewStore(env.StateRoot)
	scope, name := req.Scope, req.Name
	if err := store.Remove(scope, name); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("secret '%s' removed from %s", name, describeScope(scope))
	return cli.ExitOK
}

func scopeToken(s string) string {
	if s == "global" {
		return secrets.GlobalScope
	}
	return s
}

// readSecretValue reads the value from stdin (never argv). The value
// is rejected when it carries control characters — a piped value survives the
// trailing-only trim, and an embedded newline would start a NEW config line
// in the Squid include (an injection that PASSES `squid -k parse`).
func readSecretValue() (string, error) {
	v, err := readSecretValueRaw()
	if err != nil {
		return "", err
	}
	if err := secrets.ValidateSecretValue(v); err != nil {
		return "", err
	}
	return v, nil
}

func readSecretValueRaw() (string, error) {
	if term.IsTerminal(os.Stdin.Fd()) {
		fmt.Fprint(os.Stderr, "secret value: ")
		value, err := term.ReadPassword(os.Stdin.Fd())
		fmt.Fprintln(os.Stderr)
		return string(value), err
	}
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(raw), "\r\n"), nil
}
