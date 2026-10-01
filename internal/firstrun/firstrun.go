// Package firstrun: the implicit first-run seeding contract (ASB-SPEC §23).
// Runs on ANY command before the command's own work; never-overwrite.
package firstrun

import (
	"io/fs"
	"os"
	"path/filepath"

	"asb/internal/agents"
)

// Profiles is the seeded default profile content (§23 EXACT).
const (
	SeededPortsJSON   = "{ \"hostServices\": [], \"networkAllow\": {} }\n"
	SeededProfileJSON = "{ \"injectGitCredentials\": true }\n"
)

// Ensure performs the first-run contract (§23): create the skeleton;
// seed profiles/default + agents/claude IF ABSENT (never overwritten once
// present); no interactive wizard.
func Ensure(stateRoot string, embedded fs.FS) error {
	// 1. skeleton: profiles/, agents/, logs/ created eagerly (§23)
	for _, d := range []string{"profiles", "agents", "logs"} {
		if err := os.MkdirAll(filepath.Join(stateRoot, d), 0o755); err != nil {
			return err
		}
	}
	// 2. seed profiles/default
	if err := seedProfile(stateRoot); err != nil {
		return err
	}
	// 3. seed agents/claude
	if err := seedAgent(stateRoot, embedded); err != nil {
		return err
	}
	return nil
}

func seedProfile(stateRoot string) error {
	dir := filepath.Join(stateRoot, "profiles", "default")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeIfAbsent(filepath.Join(dir, "ports.json"), SeededPortsJSON); err != nil {
		return err
	}
	return writeIfAbsent(filepath.Join(dir, "profile.json"), SeededProfileJSON)
}

func seedAgent(stateRoot string, embedded fs.FS) error {
	dir := filepath.Join(stateRoot, "agents", "claude")
	name, manifest := agents.SeedAgent()
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o755); err != nil {
		return err
	}
	_ = name
	return writeIfAbsent(filepath.Join(dir, "agent.json"), manifest)
}

// writeIfAbsent is the content-addressed-if-absent rule (§23: the CLI writes
// these files only when missing; a user's edits are never clobbered).
func writeIfAbsent(path, content string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return os.WriteFile(path, []byte(content), 0o600)
}
