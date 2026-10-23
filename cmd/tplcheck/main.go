package main

// Render-then-parse check for BOTH cloud-init templates (run on template
// edits): expands each through the real renderer (includes + pubkey token)
// and parses the result as YAML, catching indent/tab/format errors before a
// 20-minute template build fails on them.
//
//	go run ./cmd/tplcheck

import (
	"fmt"
	"io/fs"
	"os"

	"asb/internal/app"
	"asb/internal/artifacts"
	"asb/internal/vmfactory"

	"gopkg.in/yaml.v3"
)

func main() {
	var root fs.FS = app.Artifacts()
	failed := false
	for _, name := range []string{
		"sandbox-template.user-data.yaml.template",
		"gateway-template.user-data.yaml.template",
	} {
		// Each template renders for EVERY provider — each render must
		// resolve its provider-selected fragments AND parse as YAML.
		for _, provider := range []string{"hyperv", "libvirt"} {
			// The sandbox template carries the build-option-gated nested
			// package block; both shapes must render (the flag is part of the
			// template's identity, and a broken --nested render would only
			// surface at `asb build --nested` on a real host).
			for _, nested := range []bool{false, true} {
				label := provider
				if name == "sandbox-template.user-data.yaml.template" {
					label = fmt.Sprintf("%s,nested=%v", provider, nested)
				}
				if err := check(name, provider, nested, root); err != nil {
					fmt.Fprintf(os.Stderr, "%s[%s]: %v\n", name, label, err)
					failed = true
				}
			}
		}
	}
	if failed {
		os.Exit(1)
	}
}

func check(name, provider string, nested bool, root fs.FS) error {
	file, err := fs.ReadFile(root, name)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	// Resolve the build-option token BEFORE Render (Render's guard exists to
	// catch callers that forget; tplcheck must exercise the resolved shape).
	// The gateway template never carries the token, so the flag is a no-op
	// there and both iterations render the same body.
	// Resolve the build-option tokens (nested packages + build proxy) before
	// Render: they are build choices, not provider choices, and Render's guard
	// rejects a survivor. "" proxy = the direct-egress shape.
	body := vmfactory.ExpandBuildTokensForRender(string(file), nested, "", "")
	rendered, err := artifacts.Render(artifacts.SubstituteProvider(body, provider), "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIplaceholder-for-tplcheck placeholder@asb", root)
	if err != nil {
		return fmt.Errorf("render: %w", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
		fmt.Fprintf(os.Stderr, "---\n%s\n", snippet(rendered))
		return fmt.Errorf("yaml parse: %w", err)
	}
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	fmt.Printf("%s[%s]: renders + parses as YAML OK (%d bytes; keys: %v)\n", name, provider, len(rendered), keys)
	return nil
}

// snippet prints the lines around the first error location reported by yaml.
func snippet(s string) string {
	const max = 40
	lines := splitLines(s)
	if len(lines) > max {
		lines = lines[:max]
	}
	out := ""
	for i, l := range lines {
		out += fmt.Sprintf("%4d: %s\n", i+1, l)
	}
	return out
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
