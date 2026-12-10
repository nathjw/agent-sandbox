# Choosing an agent

Load the [example configuration](https://github.com/nathjw/agent-sandbox-config-example)
first. Claude is used in the README walkthrough; the same sandbox can run
other agents against the same project:

```sh
asb run sandbox-demo --agent codex
asb run sandbox-demo --agent opencode
```

Each agent gets its own workspace home and sessions. `--agent` applies to one
run; to change the default use:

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
The example disables Claude.ai connectors; enable the connectors you need in
your own settings and allow their endpoints. See [Claude OAuth](claude-oauth.md).

## Codex

The definition installs `@openai/codex` and sets `CODEX_HOME` to the persistent
workspace agent home. Use Codex's own authentication for your chosen provider,
or configure an API-key flow using [gateway injection](authentication.md).
`asb auth login` currently manages Claude, not Codex subscriptions.

A native login performed inside the sandbox stores credentials there. The
gateway cannot hide a credential that you enter directly into an agent.
Follow the [Codex authentication guide](https://developers.openai.com/codex/auth/)
for supported login methods. For a headless sandbox, choose device-code login
in the Codex sign-in UI and complete it in your host browser; account policy
must permit that login method. The example allows `api.openai.com`,
`auth.openai.com` and `chatgpt.com`; additional login or transport endpoints
must be explicitly added if your chosen flow needs them.

WebSocket upgrades are disabled in the example. If your Codex transport needs
them, add an exact endpoint/path grant as described in [WebSockets](networking.md#websocket-wss).

## OpenCode

The definition installs `@opencode/cli`. It keeps configuration, data, state
and cache under the workspace's persistent agent home and assigns a service
port per workspace. Its shipped settings are empty, so it carries no personal
provider, model, theme or plugin preferences.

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
uses DSH's default permission behaviour and disables telemetry. It includes no
private model gateway, MCP server or account-specific model catalogue.

[Documentation index](README.md) · [Getting started](../README.md)
