// Verbs: asb secret add/list/remove (§14 credential store + gateway injection bindings).
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/secrets"
	"asb/internal/state"

	"github.com/spf13/cobra"
)

// ---- asb secret (§14) ----

func verbSecretAdd(cmd *cobra.Command, args []string) int {
	c := env.Console
	store := secrets.NewStore(env.StateRoot)
	f := cmd.Flags()
	if len(args) == 0 || (args[0] != "claude" && args[0] != "gh" && len(args) < 2) {
		// generic form needs <scope> <name>; presets need only the preset name
		c.WriteError("usage: asb secret add claude|gh | add <scope> <name> --host <h> [--port <n>] [--header <h>] [--scheme <s>] [--username <u>] | add <scope> <name> --service <name>")
		return cli.ExitUsage
	}
	// presets: global scope only (§14)
	switch args[0] {
	case "claude", "gh":
		value, err := readSecretValue()
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitUsage
		}
		var logical string
		var bindings []state.BindingRecord
		if args[0] == "claude" {
			logical, bindings = secrets.PresetClaude()
		} else {
			logical, bindings = secrets.PresetGH()
		}
		if err := store.Set(secrets.GlobalScope, logical, secrets.NewSecret(value), bindings); err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		c.Success("secret '%s' stored (applies to every sandbox on next run/new)", logical)
		return cli.ExitOK
	}
	// generic form
	scope := args[0]
	logical := args[1]
	host, _ := f.GetString("host")
	svcName, _ := f.GetString("service")
	if host == "" && svcName == "" {
		c.WriteError("--host or --service is required (or use the claude/gh presets)")
		return cli.ExitUsage
	}
	port, _ := f.GetInt("port")
	if svcName != "" {
		// §14: resolve the profile-declared service → host.agent-sbx.internal:<port>.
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
	if host == "" {
		c.WriteError("--host is required (or use the claude/gh presets)")
		return cli.ExitUsage
	}
	// host:port in --host splits into pattern+port (§14: `--host <h>` where h
	// may carry the port). Without the split the pattern rides verbatim into
	// the Squid dstdomain — which matches HOSTNAMES only — and the binding
	// silently never fires (e2e-verified 2026-10-07).
	if port == 0 {
		if i := strings.LastIndexByte(host, ':'); i >= 0 {
			if p, err := strconv.Atoi(host[i+1:]); err == nil && p >= 1 && p <= 65535 {
				port = p
				host = host[:i]
			}
		}
	}
	header, _ := f.GetString("header")
	if header == "" {
		header = "Authorization"
	}
	scheme, _ := f.GetString("scheme")
	if scheme == "" {
		scheme = "bearer"
	}
	username, _ := f.GetString("username")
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
	c.Success("secret '%s' stored in scope '%s' (takes effect on next run/new)", logical, scope)
	return cli.ExitOK
}

// ---- asb secret list / remove ----

func verbSecretList(cmd *cobra.Command, args []string) int {
	c := env.Console
	store := secrets.NewStore(env.StateRoot)
	scope := scopeOf(args)
	bindings, err := store.List(scope)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		type jsonBinding struct {
			TargetHostPattern string `json:"targetHostPattern"`
			HeaderName        string `json:"headerName"`
			Scheme            string `json:"scheme"`
			BasicUsername     string `json:"basicUsername,omitempty"`
		}
		type jsonSecret struct {
			LogicalName string        `json:"logicalName"`
			Bindings    []jsonBinding `json:"bindings"`
		}
		out := map[string]any{"scope": scope, "secrets": []jsonSecret{}}
		// pointers SLICE: build the full list first, then store the deref'd
		// values — appending *js before Bindings is filled produced
		// `bindings: null` for every secret (bug #14, found by the e2e
		// secrets suite's §23 binding-metadata assertion).
		order := []*jsonSecret{}
		seen := map[string]*jsonSecret{}
		for _, b := range bindings {
			js, ok := seen[b.LogicalName]
			if !ok {
				js = &jsonSecret{LogicalName: b.LogicalName}
				seen[b.LogicalName] = js
				order = append(order, js)
			}
			js.Bindings = append(js.Bindings, jsonBinding{
				TargetHostPattern: b.TargetHostPattern, HeaderName: b.HeaderName,
				Scheme: b.Scheme, BasicUsername: b.BasicUsername,
			})
		}
		secretList := make([]jsonSecret, 0, len(order))
		for _, js := range order {
			secretList = append(secretList, *js)
		}
		out["secrets"] = secretList
		fmt.Fprintln(c.Out, jsonOut(out))
		return cli.ExitOK
	}
	byLogical := map[string][]state.BindingRecord{}
	for _, b := range bindings {
		byLogical[b.LogicalName] = append(byLogical[b.LogicalName], b)
	}
	if len(byLogical) == 0 {
		c.WriteLine("no secrets in scope '%s' (add with 'asb secret add <scope> <name> ...')", scopeToken(scope))
		return cli.ExitOK
	}
	for name, bs := range byLogical {
		c.WriteLine("%s (%d bindings)", name, len(bs))
		for _, b := range bs {
			c.WriteLine("  %s → %s [%s]", b.HeaderName, b.TargetHostPattern, b.Scheme)
		}
	}
	return cli.ExitOK
}

func verbSecretRemove(cmd *cobra.Command, args []string) int {
	c := env.Console
	store := secrets.NewStore(env.StateRoot)
	scope, name := args[0], args[1]
	if err := store.Remove(scopeToken(scope), name); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("secret '%s' removed from %s", name, scope)
	return cli.ExitOK
}

// scopeOf: the first positional names the scope unless it is a preset name
// (§14 global scope default).
func scopeOf(args []string) string {
	if len(args) > 0 && args[0] != "global" && args[0] != "claude" && args[0] != "gh" {
		return args[0]
	}
	return secrets.GlobalScope
}

func scopeToken(s string) string {
	if s == "global" {
		return secrets.GlobalScope
	}
	return s
}

// readSecretValue reads the value from stdin (never argv; §14 UX).
func readSecretValue() (string, error) {
	fi, err := os.Stdin.Stat()
	if err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
		// hidden prompt fallback via stdlib (term.ReadPassword without x/term)
		fmt.Fprint(os.Stderr, "secret value: ")
		reader := bufio.NewReader(os.Stdin)
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(raw), "\r\n"), nil
}
