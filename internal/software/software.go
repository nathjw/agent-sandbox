// Package software describes the executable shared by one or more manifests.
// Update adapters have fixed argv and never evaluate manifest shell fragments.
package software

import (
	"fmt"

	"golang.org/x/mod/semver"
)

type Spec struct {
	Executable string `json:"executable"`
	Package    string `json:"package"`
	Desired    string `json:"desired"`
	Tested     string `json:"tested,omitempty"`
	Pinned     bool   `json:"pinned,omitempty"`
	Probe      string `json:"probe"`
	Update     string `json:"update"`
	Health     string `json:"health"`
}

var packages = map[string]string{
	"codex":    "@openai/codex",
	"opencode": "@opencode/cli",
	"dsh":      "@deepseek-ai/dsh",
	"claude":   "@anthropic-ai/claude-code",
}

func (s *Spec) Validate(cli string) error {
	if s == nil {
		return nil
	}
	if s.Executable != cli || s.Package == "" || packages[cli] != s.Package {
		return fmt.Errorf("unsupported software package %q for %q", s.Package, cli)
	}
	if s.Update != "npm-stage" || s.Probe != "--version" || s.Health != "--help" {
		return fmt.Errorf("unsupported software update, probe or health action for %q", cli)
	}
	if s.Desired != "latest" && !validVersion(s.Desired) || s.Tested != "" && !validVersion(s.Tested) {
		return fmt.Errorf("software requires latest or an exact desired version and an optional exact tested version")
	}
	return nil
}

func validVersion(v string) bool {
	return semver.Canonical("v"+v) == "v"+v
}
