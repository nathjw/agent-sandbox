// Package firstrun: the implicit first-run seeding contract.
// Runs on ANY command before the command's own work; never-overwrite.
package firstrun

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"asb/internal/agents"
	"asb/internal/harnesses"
	"asb/internal/secrets"
)

// seedAllowGroups is the FULL seeded egress set. Everything lives in
// the profile's ports.json — there is NO baked/hidden union in the CLI
// (EffectiveAllowlist renders ONLY the profile) — so an operator can fine-
// tune any line. Groups are labels (never matched). The Go table (not a
// JSON const) keeps the exact list in one table while
// letting the seed stay deterministic.
var seedAllowGroups = map[string][]string{
	"anthropic": {
		"api.anthropic.com",
		"claude.ai",
		"downloads.claude.ai",
		"mcp-proxy.anthropic.com",
		"platform.claude.com",
	},
	"github": {
		"api.github.com",
		"codeload.github.com",
		"cli.github.com",
		"github.com",
		"objects.githubusercontent.com",
		"raw.githubusercontent.com",
		"release-assets.githubusercontent.com",
		"uploads.github.com",
	},
	"node-python": {
		"registry.npmjs.org",
		"pypi.org",
		"files.pythonhosted.org",
	},
	"ubuntu": {
		"archive.ubuntu.com",
		"security.ubuntu.com",
		// cloud-images.ubuntu.com: the NOBLE BASE IMAGE (`asb build`). On a
		// bare host this is not needed — the host dials out directly and no
		// sandbox allowlist is involved. It IS required when asb runs INSIDE a
		// sandbox (a nested host): that sandbox's build goes through its OWN
		// gateway, whose allowlist is this seed, and the two-layer chain
		// intersects with the outer policy. Without the entry the inner build
		// fails 403 even though the outer host allows it (verified live).
		"cloud-images.ubuntu.com",
		"deb.nodesource.com",
		"api.snapcraft.io",
		"dashboard.snapcraft.io",
		"*.snapcraftcontent.com",
		"login.ubuntu.com",
	},
	"dotnet": {
		"dot.net",
		"aka.ms",
		"builds.dotnet.microsoft.com",
	},
	"docker": {
		"download.docker.com",
		"auth.docker.io",
		"registry-1.docker.io",
		// Docker redirects every blob GET (307) to production.cloudfront.docker.com
		// — the host Docker's own allowlist documents for Pull/Push. Without it a
		// pull authenticates and fetches the manifest, then dies on the layer
		// ("unexpected status from GET request ... 403 Forbidden"), which looks
		// like a registry failure rather than a firewall gap.
		"production.cloudfront.docker.com",
		// production.cloudflare.docker.com resolves and is CDN-served, so it is
		// kept as a belt-and-braces entry for older clients/mirrors that still
		// reference it.
		"production.cloudflare.docker.com",
		"ghcr.io",
	},
	"microsoft": {
		"mcr.microsoft.com",
		"*.data.mcr.microsoft.com",
		"update.code.visualstudio.com",
		"vscode.download.prss.microsoft.com",
		"marketplace.visualstudio.com",
		"*.gallerycdn.vsassets.io",
		"*.vscode-cdn.net",
		"*.vscode-unpkg.net",
		"www.microsoft.com",
	},
	"certificates": {
		"digicert.com",
		"*.digicert.com",
	},
	"packages": {
		"nuget.org",
		"api.nuget.org",
		"feedz.io",
		"f.feedz.io",
		"registry.terraform.io",
		"proxy.golang.org",
		"sum.golang.org",
	},
	"mcps": {
		"context7.com",
	},
	"docs": {
		"docs.renovatebot.com",
	},
}

// SeededPortsJSON renders the seed deterministically from seedAllowGroups.
func SeededPortsJSON() string {
	labels := make([]string, 0, len(seedAllowGroups))
	for k := range seedAllowGroups {
		labels = append(labels, k)
	}
	sort.Strings(labels)
	var sb strings.Builder
	sb.WriteString("{\n")
	sb.WriteString("  \"hostServices\": [],\n")
	sb.WriteString("  \"networkAllow\": {\n")
	for i, label := range labels {
		hosts := append([]string(nil), seedAllowGroups[label]...)
		sort.Strings(hosts)
		sb.WriteString("    \"" + label + "\": [\n")
		for j, h := range hosts {
			comma := ","
			if j == len(hosts)-1 {
				comma = ""
			}
			sb.WriteString("      \"" + h + "\"" + comma + "\n")
		}
		comma := ","
		if i == len(labels)-1 {
			comma = ""
		}
		sb.WriteString("    ]" + comma + "\n")
	}
	sb.WriteString("  }\n")
	sb.WriteString("}\n")
	return sb.String()
}

// SeededProfileJSON is the seeded default profile.json. The distro is
// explicit: a profile must name its sandbox guest, there is no implicit
// default (edit it to \"kali\" for a Kali sandbox).
const SeededProfileJSON = "{ \"distro\": \"ubuntu\", \"injectGitCredentials\": true }\n"

// Ensure performs the first-run contract: create the skeleton;
// seed profiles/default, the agents/ seed set, and the harnesses/ seed set
// IF ABSENT (never overwritten once present); no interactive wizard.
func Ensure(stateRoot string, embedded fs.FS) error {
	// 0. host secrets key: the age identity keyfile is ensured BEFORE
	// any command's work, so the secret store is never reached without it
	// (the store fails loudly on a missing key — fail-closed, no plaintext
	// fallback). Linux only: the Windows DPAPI path needs no keyfile and the
	// Windows behavior stays byte-identical (no key, no keys/ dir).
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if _, err := secrets.EnsureAgeKey(stateRoot); err != nil {
			return err
		}
	}
	// 1. skeleton: profiles/, agents/, harnesses/, logs/ created eagerly
	for _, d := range []string{"profiles", "agents", "harnesses", "logs"} {
		if err := os.MkdirAll(filepath.Join(stateRoot, d), 0o755); err != nil {
			return err
		}
	}
	// 2. seed profiles/default
	if err := seedProfile(stateRoot); err != nil {
		return err
	}
	// 3. seed agents (claude, codex, opencode — the seed set)
	if err := seedAgents(stateRoot); err != nil {
		return err
	}
	// 4. seed harnesses (dsh — manifest only)
	if err := seedHarnesses(stateRoot); err != nil {
		return err
	}
	return nil
}

func seedProfile(stateRoot string) error {
	dir := filepath.Join(stateRoot, "profiles", "default")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeIfAbsent(filepath.Join(dir, "ports.json"), SeededPortsJSON()); err != nil {
		return err
	}
	return writeIfAbsent(filepath.Join(dir, "profile.json"), SeededProfileJSON)
}

func seedAgents(stateRoot string) error {
	for _, name := range agents.SeedAgentNames() {
		dir := filepath.Join(stateRoot, "agents", name)
		manifest, _ := agents.SeedAgent(name)
		if err := os.MkdirAll(filepath.Join(dir, "config"), 0o755); err != nil {
			return err
		}
		if err := writeIfAbsent(filepath.Join(dir, "agent.json"), manifest); err != nil {
			return err
		}
	}
	return nil
}

// seedHarnesses writes the seed harness manifests. Manifest ONLY: no
// config/ subdir and no seed config ships with asb — the user's portable
// config seed tree rides the asb config git repo
// (harnesses/<name>/config/) or a manual edit in the state root; a shipped
// config would run a first-boot dance for a config the user didn't choose.
func seedHarnesses(stateRoot string) error {
	for _, name := range harnesses.SeedHarnessNames() {
		dir := filepath.Join(stateRoot, "harnesses", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		manifest, _ := harnesses.SeedHarness(name)
		if err := writeIfAbsent(filepath.Join(dir, "harness.json"), manifest); err != nil {
			return err
		}
	}
	return nil
}

// writeIfAbsent is the content-addressed-if-absent rule: the CLI writes
// these files only when missing; a user's edits are never clobbered.
func writeIfAbsent(path, content string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return os.WriteFile(path, []byte(content), 0o600)
}
