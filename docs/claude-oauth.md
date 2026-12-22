# Claude Code OAuth

`asb auth` signs in on the host and supplies access tokens to gateways. Claude
Code in the sandbox receives public placeholders with the full login scopes,
so it can discover and use claude.ai connectors.

## Use an existing host login

```sh
asb auth login claude --import-local
asb run mybox
asb auth status
```

The import links the native credential directory (`CLAUDE_CONFIG_DIR`, or
`~/.claude`). Claude Code on the host owns refresh and its cross-process locks.
When renewal is due, asb runs `claude mcp list` in that directory, without a
model request, then reads the updated credential. This avoids competing copies
of a rotating refresh token. Keep the host `claude` executable installed.

## Use a dedicated asb login

```sh
asb auth login claude
asb new --profile development --agent claude --name mybox
asb run mybox
```

The login opens the browser on the host. A loopback callback validates state
and exchanges the authorization code with S256 PKCE. Access and refresh tokens
are stored in asb's encrypted host credential store (DPAPI on Windows, age on
Linux). The provider endpoints, scopes, PKCE client, and token store are separate
from the Claude-specific sandbox setup.

`asb auth login claude --force` opens a new authorization flow. If a local login
is linked, it uses the host Claude Code login flow. To switch from a linked login
to a dedicated login, run `asb auth logout claude` first.

## Renewal and recovery

`asb new`, `asb start`, `asb run` and `asb harness` deploy the login.
A detached host worker renews the session before expiry and updates registered,
running gateways over their SSH management channel. One host process owns
renewal; gateways persist only access tokens in their restricted Squid include.
The sandbox never receives a real access token or refresh token.

Custom agent definitions whose `agent.json` declares `"name": "claude"` receive
the same managed login in their workspace config directory. This includes an
alias such as `asb run mybox --agent custom-claude` on its first launch.

Setup checks all Claude homes in one guest operation, reuses the invocation's
management-address snapshot, and leaves matching credential and metadata files
untouched. Missing credentials are repaired on the next run. See
[startup performance](startup-performance.md) for timings and diagnostics.

The worker checks every 30 seconds and renews within five minutes of expiry.
Temporary failures retain credentials for retry. The next asb session checks
the login with the provider; an access-token rejection gets one renewal attempt.
An expired or revoked login brings browser authorization back to that host
command. The background worker never opens a browser.

After a host restart, open Agent Sandbox Desktop or run `asb auth ensure-renewal`
to restart renewal for registered gateways. Both reuse a healthy worker and
skip startup when no login is configured. Neither starts a VM.

`asb auth status` reports expiry and worker health without printing credentials.
Worker diagnostics are under `~/.asb/oauth/worker.log`; the heartbeat is
`worker.json`. The worker uses a versioned copy of the CLI executable so it
survives `go run` cleanup and does not lock the installed Windows CLI binary.

On Windows, the worker needs Hyper-V access. If your account is outside
Hyper-V Administrators, run `asb auth ensure-renewal` as administrator.

If the desktop cannot find Codex or the CLI for a linked Claude login,
run `asb auth ensure-renewal` in a shell with the required tools on `PATH`.
That shell can replace a worker missing a required CLI even on the same build.
When the desktop lacks a required tool, it keeps a working shell worker and
defers the upgrade without blocking sandbox or harness launches. For older
workers that do not report their tools, run the updated CLI from a shell with
all required tools to complete the upgrade.

Each renewal startup compares the worker's binary fingerprint with the
invoking CLI. When replacing the worker, asb requests shutdown,
allows the current refresh and gateway-update cycle to finish, then starts
the current executable after the old worker releases its lifetime lock.
Saved credentials and gateway registrations survive the handoff.

Concurrent commands coordinate through a separate startup lock, so they
converge on one worker. A crashed worker's stale heartbeat does not prevent
recovery: the lifetime lock determines whether a worker is actually active.
The first upgrade of a worker without the shutdown protocol waits for the
credential lock before stopping a verified process, protecting any token
rotation already in progress. No new login is required for a worker upgrade.

```sh
asb auth logout claude
```

Logout removes asb's login and updates running registered gateways. Stopped
gateways converge on their next start. It does not remove or revoke a linked
native host login. Restart an already-open Claude session after changing login
mode so it reloads its environment and credential placeholders.

## Connectors and network policy

The example `development` profile allows `api.anthropic.com` for inference
and connector discovery. Connector traffic also needs `mcp-proxy.anthropic.com`.
In [your own copy of the example](../README.md#make-the-config-yours), add
`mcp-proxy.anthropic.com` to the `networkAllow.anthropic` array in
`profiles/development/ports.json`. Commit the change on `main` and push it
if ASB tracks a remote fork. Run `asb config pull` to sync your changes.
OAuth does not add allowlist entries or grant direct network access.

Token injection uses HTTPS port 443 and the sandbox's source address. An enabled
OAuth login takes precedence over static Claude header bindings. Native token
exchanges and API-key creation are blocked in the sandbox; authorize through
the host command.

The inference-only `claude setup-token` / `CLAUDE_CODE_OAUTH_TOKEN` path does not
fetch claude.ai connectors. The managed full-login placeholders override that
environment setting. See [Claude Code authentication](https://code.claude.com/docs/en/authentication)
and [claude.ai connectors](https://code.claude.com/docs/en/mcp#use-mcp-servers-from-claudeai).

### Choose connectors per agent

Put connector preferences in `agents/<agent>/config/settings.json` in the config
repo. Claude's `deniedMcpServers` setting blocks individual connectors by their
display names, including the `claude.ai ` prefix:

```json
{
  "disableClaudeAiConnectors": false,
  "deniedMcpServers": [
    { "serverName": "claude.ai Gmail" },
    { "serverName": "claude.ai Google Calendar" }
  ]
}
```

Other connectors remain available. Remove an entry to stop blocking that
connector, or set `disableClaudeAiConnectors` to `true` to disable all of them.
See Claude's [deniedMcpServers reference](https://code.claude.com/docs/en/settings-reference#deniedmcpservers).

`asb run --agent claude` receives `agents/claude/config/settings.json` in its
workspace agent home. A global Claude process, including one launched by
`asb harness orchestrator`, receives the definition selected by the sandbox
profile's `globalAgents.claude` mapping at `/home/agent/.claude/settings.json`.
For example, `"globalAgents": { "claude": "custom-claude" }` uses
`agents/custom-claude/config/settings.json` for global Claude. Each definition can
carry its own list.

Publish the config repo changes and run `asb config pull` to sync them to the
host. The next `asb run` or `asb harness` refreshes the guest's settings. Restart
existing Claude sessions to load the changes.

The `/mcp` toggle stores a separate, project-specific `disabledMcpServers` list
in Claude's `.claude.json`. It still applies alongside the settings denylist;
if a connector remains disabled after removing its denylist entry, re-enable
the project toggle too. Keep `.claude.json` as local state: it also holds
onboarding, account, trust, and other project preferences. The settings seed
does not replace that file.

## Live verification

With cached templates and a host Claude login on Linux:

```sh
ASB_OAUTH_LIVE_TEST=1 go test ./internal/app -run '^TestOAuthLive$' -v -count=1 -timeout 20m
```

The test creates a disposable VM pair, checks full-login recognition for the
default CLI and a custom alias on its first launch and warm refresh, checks real
connector connections, applies the renewal deployment, grows root and workspace
filesystems, and removes its VM and disk resources. It uses the cached template
disks directly without rebuilding or sweeping shared templates. Unit tests use
local HTTP servers for PKCE, refresh rotation, revocation, and failure recovery.
