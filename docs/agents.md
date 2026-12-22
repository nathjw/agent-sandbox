# Choosing an agent

Load the [example configuration](https://github.com/nathjw/agent-sandbox-config-example)
first. Claude is used in the README walkthrough; the same sandbox can run
other agents against the same project:

```sh
asb run sandbox-demo --agent codex
asb run sandbox-demo --agent opencode
```

Each agent gets its own workspace home and sessions, including its own tmux
session for tabs. `--agent` applies to one run; to change the default use:

```sh
asb workspace set-agent sandbox-demo --agent codex
```

Installation is automatic on first use. Authentication is separate: an agent
definition does not include a subscription or credential.

## Claude Code

Use the host-managed login from the walkthrough:

```sh
asb auth login claude
asb run sandbox-demo --agent claude
```

To reuse an existing host login, use `asb auth login claude --import-local`.
The example retains feature switches and auxiliary-tool deny rules while
allowing normal in-VM coding with `bypassPermissions`. It disables
nonessential traffic, bundled skills, remote control, workflows, artifacts and
Claude.ai connectors. Enable connectors deliberately and allow their endpoints. See [Claude OAuth](claude-oauth.md).

## Codex

The definition installs `@openai/codex` and sets `CODEX_HOME` to the persistent
workspace agent home. For a ChatGPT subscription, use the
[host-managed Codex login](authentication.md#codex-login).

```sh
asb auth login codex --import-local
asb run sandbox-demo --agent codex
```

Omit `--import-local` for a dedicated login. You can also configure an
[API key through the gateway](authentication.md#api-keys-through-the-gateway).
The example allows `chatgpt.com` for Codex.

WebSocket upgrades are disabled in the example. If your Codex transport needs
them, add an exact endpoint/path grant as described in [WebSockets](networking.md#websocket-wss).

## OpenCode

The definition installs `@opencode/cli`. It keeps configuration, data, state
and cache under the workspace's persistent agent home and assigns a service
port per workspace. The example retains LSP, broad in-VM permissions and
portable CLI theme defaults. It includes no private provider, pinned model
catalogue or MCP connection.

Choose a provider using [OpenCode's setup guide](https://opencode.ai/docs/).
Add that provider's API and authentication destinations to your profile; the
example includes the public Anthropic, OpenAI and DeepSeek APIs. Credentials
entered directly into OpenCode remain in its sandbox state. Host-managed
header injection is an alternative for compatible API-key providers.

## DSH

For the browser interface, start the [DSH harness](harnesses.md#dsh-browser-interface):

```sh
asb harness dsh sandbox-demo
```

The example also includes a headless agent using the same persistent DSH home:

```sh
asb run sandbox-demo --agent dsh -- "Inspect the project and run its tests"
```

Set up the model provider through the browser interface first. DSH headless
runs a task and exits; it is not an interactive terminal chat. The example
retains a trimmed Web coding preset and disables telemetry, built-in web tools
and plugin-management tools. DSH Web uses `danger-full-access` inside the VM;
headless/ACP retain their launch permission defaults. There is no private
model gateway, MCP server or account-specific model catalogue.

[Documentation index](README.md) · [Getting started](../README.md)

## Software updates

Run these commands on the host. Use `asb start dev` first if the sandbox is
stopped. CLI probes and downloads run as the guest agent with the existing
gateway policy. A check does not install packages, switch executables, start
services or pull configuration.

```sh
asb update dev --check
asb update dev --agent codex --check
asb update dev --agent codex
asb update dev --harness dsh
asb update dev --all
```

The default check covers the profile's global CLI mappings, workspace defaults
and previously provisioned agents, linked config harnesses and recorded
services. An explicit selection can install an absent npm tool. Bulk apply
lists the plan and asks for confirmation. It skips missing, pinned, unsupported
and unmanaged software. A failed check or activation for a selected package
returns a failure exit while other eligible changes can still finish.

For example, add this optional member to `agents/codex/agent.json`.

```json
{
  "software": {
    "executable": "codex",
    "package": "@openai/codex",
    "desired": "latest",
    "probe": "--version",
    "update": "npm-stage",
    "health": "--help"
  }
}
```

Use `desired` to follow the latest release or select an exact version. ASB
refuses downgrades. Optional `tested` records an exact version for reference.
Set `pinned` to `true` to freeze the current executable across all aliases.
The supported npm identities are `@openai/codex`, `@opencode/cli`,
`@deepseek-ai/dsh` and `@anthropic-ai/claude-code`. Custom harness scripts
have no staged update action.

For Claude Code installed by the sandbox template or the example configuration,
use **Software updates** in Desktop or `asb update dev --agent claude`. ASB
recognizes the native launcher at `~/.local/bin/claude` pointing into
`~/.local/share/claude/versions/`. Keep the example's `npm-stage` policy.
ASB uses the native release manifest at `downloads.claude.ai` for this layout,
checks the Linux binary's SHA-256 and tests it in a temporary home before
switching the launcher. The previous binary stays in the native versions
directory. Claude's own automatic update settings remain independent of ASB.

For an older npm installation, review the detected package and executable
first. Use `asb update dev --agent codex --adopt` to explicitly manage and
update a matching legacy npm symlink under `~/.local/bin`. ASB refuses PATH
overrides, unrelated links and modified receipts. Normal install and force
install flows record ownership only when the tool was absent before install.

ASB stages npm versions under `~/.local/share/asb-tools/<executable>/`
and verifies the package, binary version and help command using a temporary
home. Each upgraded npm version retains a `previous` link next to its `bin`
directory for recovery. Keep earlier directories while their targets may
still be needed.

For both installation types ASB rechecks activity before replacing the link.
Active CLI processes, a running DSH Web unit or uncertain activity defer the
switch. Stop the tool when safe, repeat the update and launch it again. No
restart runs in the background. A failed activation restores the previous link.

[Orchestrator](harness-bundles.md) retains its GitHub bundle receipts, backups
and managed daemon idle claim. Its host-only release check cannot certify
guest idleness. A local bundle or exact release stays out of bulk updates.

Run `asb config pull` separately to refresh definitions. Software updates do
not seed settings, migrate homes or change workspace install stamps.
`--force-agent-install`, `--force-harness-install` and `--reseed` retain their
normal launch and configuration behavior.
