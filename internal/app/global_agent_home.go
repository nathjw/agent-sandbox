package app

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"asb/internal/guest"
)

//go:embed global_agent_home.py
var globalAgentHomeScript string

//go:embed global_agent_dirs.py
var globalAgentDirsScript string

// prepareGlobalAgentDirs batches ordinary CLI homes in one guest call.
// File transfers create missing directories as root even for agent-owned files.
func prepareGlobalAgentDirs(ctx context.Context, sb *GuestAdapter, targets []globalAgentTarget) error {
	var dirs []string
	for _, target := range targets {
		if target.PersistentHome == "" && len(target.Files) != 0 {
			dirs = append(dirs, target.Dest)
		}
	}
	if len(dirs) == 0 {
		return nil
	}
	argv := guest.RootBashScriptInvocation("global-agent-dirs", guest.PythonStdin(globalAgentDirsScript, dirs...))
	code, _, stderr, err := sb.execRoot(ctx, argv, 30*time.Second)
	if err != nil {
		return fmt.Errorf("prepare global agent directories: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("prepare global agent directories: %s", stderr)
	}
	return nil
}

// bindGlobalAgentHome preserves the default home before replacing it with a
// link. Its result tells the refresh gate when the persistent seed is absent.
func bindGlobalAgentHome(ctx context.Context, sb *GuestAdapter, target globalAgentTarget) (bool, error) {
	if target.PersistentHome == "" {
		return false, nil
	}
	home := guest.POSIXSingleQuote(target.PersistentHome)
	setup := "set -eu\nif [ -L " + home + " ] || { [ -e " + home + " ] && [ ! -d " + home + " ]; }; then echo 'persistent home is not a directory' >&2; exit 1; fi\n" +
		"if [ ! -d " + home + " ]; then install -d -m 700 -o agent -g agent -- " + home + "; echo created; else chown agent:agent -- " + home + "; chmod 700 -- " + home + "; fi"
	code, stdout, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("global-agent-home", setup), 30*time.Second)
	if err != nil {
		return false, fmt.Errorf("prepare %s persistent home: %w", target.CLI, err)
	}
	if code != 0 {
		return false, fmt.Errorf("prepare %s persistent home: %s", target.CLI, stderr)
	}
	created := strings.TrimSpace(stdout) == "created"
	command := "python3 - " + guest.POSIXSingleQuote(target.Dest) + " " + guest.POSIXSingleQuote(target.PersistentHome) + " " + guest.POSIXSingleQuote(target.CLI) + " <<'ASB_GLOBAL_HOME'\n" + globalAgentHomeScript + "\nASB_GLOBAL_HOME"
	code, stdout, stderr, err = sb.execDirect(ctx, guest.PlainAgentArgs(command), 2*time.Minute)
	if err != nil {
		return false, fmt.Errorf("bind %s global home: %w", target.CLI, err)
	}
	if code != 0 {
		return false, fmt.Errorf("bind %s global home: %s", target.CLI, stderr)
	}
	if stderr != "" {
		Logf("global home %s: %s", target.CLI, stderr)
	}
	var result struct {
		Created bool `json:"created"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		return false, fmt.Errorf("bind %s global home result: %w", target.CLI, err)
	}
	return created || result.Created, nil
}

// refreshGlobalAgentHomes repairs ownership and links without overwriting
// live configuration when the seed hash is unchanged.
func refreshGlobalAgentHomes(ctx context.Context, sb *GuestAdapter, targets []globalAgentTarget) error {
	if err := prepareGlobalAgentDirs(ctx, sb, targets); err != nil {
		return err
	}
	for _, target := range targets {
		created, err := bindGlobalAgentHome(ctx, sb, target)
		if err != nil {
			return err
		}
		if created {
			if err := pushGlobalAgentTargets(ctx, sb, []globalAgentTarget{target}); err != nil {
				return err
			}
		}
	}
	return nil
}
