// Package testconfig supplies fixtures for unit tests and asb-e2e only.
package testconfig

import (
	"os"
	"path/filepath"
)

// Write creates a configuration tree for a disposable test sandbox.
func Write(root string) error {
	for name, body := range map[string]string{
		"agents/claude/agent.json":      Claude,
		"agents/codex/agent.json":       Codex,
		"harnesses/dsh/harness.json":    DSH,
		"profiles/default/profile.json": `{"distro":"ubuntu","injectGitCredentials":true}`,
		"profiles/default/ports.json":   Ports,
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			return err
		}
	}
	return nil
}

const Claude = `{
  "name": "claude",
  "software": {"executable": "claude", "package": "@anthropic-ai/claude-code", "desired": "latest", "probe": "--version", "update": "npm-stage", "health": "--help"},
  "install": "claude --version >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash",
  "run": "claude --settings {agentHome}/settings.json {args}",
  "health": "claude --version"
}
`

const Codex = `{
  "name": "codex",
  "software": {"executable": "codex", "package": "@openai/codex", "desired": "latest", "probe": "--version", "update": "npm-stage", "health": "--help"},
  "install": "codex --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @openai/codex",
  "run": "codex {args}",
  "health": "codex --version"
}
`

const DSH = `{
  "name": "dsh",
  "software": {
    "executable": "dsh",
    "package": "@deepseek-ai/dsh",
    "desired": "latest",
    "tested": "0.2.2-rc.5",
    "probe": "--version",
    "update": "npm-stage",
    "health": "--help"
  },
  "install": "dsh --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @deepseek-ai/dsh",
  "serve": "dsh --profile web --no-open --port {port}",
  "health": "curl -so /dev/null -w '%{http_code}' http://127.0.0.1:{port}/ | grep -qE '200|401|302'",
  "port": 3080,
  "home": "/data/.config/harness/dsh",
  "homeEnv": "DSH_HOME",
  "logFile": "web.log",
  "urlPattern": "dsh web:\\s*(\\S+)",
  "env": {
    "DSH_PERMISSION_MODE": "danger-full-access",
    "DSH_TELEMETRY_DISABLED": "1"
  },
  "workdir": "/data/workspace"
}
`

const Ports = `{
  "hostServices": [],
  "networkAllow": {
    "anthropic": [
      "api.anthropic.com",
      "claude.ai",
      "downloads.claude.ai",
      "mcp-proxy.anthropic.com",
      "platform.claude.com"
    ],
    "certificates": [
      "*.digicert.com",
      "digicert.com"
    ],
    "docker": [
      "auth.docker.io",
      "download.docker.com",
      "ghcr.io",
      "production.cloudflare.docker.com",
      "production.cloudfront.docker.com",
      "registry-1.docker.io"
    ],
    "docs": [
      "docs.renovatebot.com"
    ],
    "dotnet": [
      "aka.ms",
      "builds.dotnet.microsoft.com",
      "dot.net"
    ],
    "github": [
      "api.github.com",
      "cli.github.com",
      "codeload.github.com",
      "github.com",
      "objects.githubusercontent.com",
      "raw.githubusercontent.com",
      "release-assets.githubusercontent.com",
      "uploads.github.com"
    ],
    "mcps": [
      "context7.com"
    ],
    "microsoft": [
      "*.data.mcr.microsoft.com",
      "*.gallerycdn.vsassets.io",
      "*.vscode-cdn.net",
      "*.vscode-unpkg.net",
      "marketplace.visualstudio.com",
      "mcr.microsoft.com",
      "update.code.visualstudio.com",
      "vscode.download.prss.microsoft.com",
      "www.microsoft.com"
    ],
    "node-python": [
      "files.pythonhosted.org",
      "pypi.org",
      "registry.npmjs.org"
    ],
    "packages": [
      "api.nuget.org",
      "f.feedz.io",
      "feedz.io",
      "nuget.org",
      "proxy.golang.org",
      "registry.terraform.io",
      "sum.golang.org"
    ],
    "ubuntu": [
      "*.snapcraftcontent.com",
      "api.snapcraft.io",
      "archive.ubuntu.com",
      "cloud-images.ubuntu.com",
      "dashboard.snapcraft.io",
      "deb.nodesource.com",
      "login.ubuntu.com",
      "security.ubuntu.com"
    ]
  }
}
`
