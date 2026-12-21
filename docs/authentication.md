# Authentication and credentials

## Claude login

For the README walkthrough, use one host-managed OAuth login:

```sh
asb auth login claude
asb auth status
```

This opens a browser on the host. To share an existing host Claude Code login,
use `asb auth login claude --import-local` instead and keep the host Claude CLI
installed for renewal. Choose one path; you do not need both. See
[Claude OAuth](claude-oauth.md) for renewal, connectors and logout.

The `claude` secret preset is a separate bearer-token path:
`asb secret add global claude`. It is not a universal API-key preset, and an
enabled managed OAuth login takes precedence. For a provider API key, bind
its actual header explicitly as below.

## Codex login

To share a host Codex CLI login with ASB, run

```sh
asb auth login codex --import-local
asb auth status codex
asb run sandbox-demo --agent codex
```

Import links the file-backed ChatGPT session in `$CODEX_HOME/auth.json`
(default `~/.codex/auth.json`). API keys and keyring-only logins cannot be
imported. For a separate login, run `asb auth login codex`. This runs
`codex login` on the host in a temporary Codex home and saves the session in
ASB's encrypted host store. Keep Codex on the host PATH for both modes.

The profile must allow `chatgpt.com`. For WebSocket transport, add a
[WebSocket grant](networking.md#websocket-wss) for `chatgpt.com` on port 443
with `pathPrefix` set to `/backend-api/codex/`. Login leaves network grants
unchanged. The gateway replaces the bearer on Codex API, workspace discovery,
usage and plugin requests. The sandbox receives synthetic tokens and account
metadata in its global and workspace Codex homes. Use file-based credential
storage there. ASB sets aside an existing guest `auth.json` until logout.

On `asb new`, `asb start`, `asb run` or `asb harness`, ASB checks the login
and records which providers are active on that gateway. If you add Codex to a
running Claude sandbox, run `asb run` again to activate Codex there.

The shared worker renews only active providers. It reads the latest host
credential and asks Codex to rotate it when needed using
[`account/read`](https://developers.openai.com/codex/app-server/).
Only the access token goes to the gateway. Use `asb auth status` to check
both providers and the worker. Use `asb auth login codex --force` to sign
in again with the current login mode.

`asb auth logout codex` removes the ASB login and updates running registered
gateways. Stopped pairs update on their next start. A linked host login and
any Claude login stay active. Log out of ASB before switching from a linked
login to a dedicated one.

## API keys through the gateway

Store a key on the host, with the destination and header its client uses:

```sh
asb secret add sandbox-demo anthropic-key --host api.anthropic.com --port 443 --header x-api-key --scheme raw
asb secret add sandbox-demo openai-key --host api.openai.com --port 443 --header Authorization --scheme bearer
asb secret add sandbox-demo deepseek-key --host api.deepseek.com --port 443 --header Authorization --scheme bearer
```

These are alternatives for the providers you choose, not three prerequisites.
Values are read interactively; never put a real key on the command line or in
the config repo. Configure the client to send a non-secret placeholder using
that header. Injection only operates on a matching proxied request; it does
not configure the client's provider, model or authentication mode for you.
The profile must allow the destination. To apply changes immediately, run
`asb config refresh sandbox-demo` for one running sandbox or
`asb config refresh --all` for all running sandboxes. Both commands also
apply local configuration. Otherwise, new bindings reach the gateway on the
next create/start/warm run. [DSH setup](harnesses.md#dsh-browser-interface) gives
a complete provider example.

The first argument is a sandbox ID. Replace it with `global` only when the
credential should be available to every sandbox. Sandbox-scoped bindings take
precedence over matching global bindings. Inspect names and scopes with
`asb secret list sandbox-demo`; values are not printed.

Other agents can use their own native
login, but credentials entered inside the sandbox are stored there. See
[agent setup](agents.md) and [credential boundaries](networking.md).

## GitHub credentials per owner

A fine-grained personal access token is owned by **one** user or organization:
GitHub's docs state each token "is limited to access resources owned by a
single user or organization", and the fine-grained limitations include
"access multiple organizations at once". One token therefore cannot cover both
`github.com/example-user/*` and `github.com/example-org/*`.

The example profile enables GitHub injection with `injectGitCredentials: true`.
Add a host-stored token using the commands below; the next run refreshes the
gateway bindings. The example does not include a token.

asb supports one token per top-level owner plus a default:

```bash
asb secret add global gh                 # default token (context-free calls)
asb secret add global gh:example-user          # token for github.com/example-user/*
asb secret add global gh:example-org   # token for github.com/example-org/*
asb secret add mybox gh:example-user           # sandbox-scoped override
```

The `gh` and `gh:<owner>` presets use `Authorization: token <PAT>` for both
`api.github.com` and release asset uploads to `uploads.github.com`. For an
existing setup, re-add each GitHub token you want to use for uploads in its
original scope. If only the global preset includes uploads, a sandbox with
an older preset uses the global token for uploads and its own token for the
other GitHub hosts. Ensure `networkAllow` in the profile's `ports.json`
includes `uploads.github.com`. The example `development` profile includes it.

The gateway selects the token from the request:

- git/REST paths: `github.com/<owner>/…`, `api.github.com/repos/<owner>/…`,
  `uploads.github.com/repos/<owner>/…`, `/orgs/<owner>/…`, `/users/<owner>/…`
- `gh` GraphQL: the endpoint is always `/graphql`, so the sandbox-side `gh`
  shim sends a public `asb-gh-owner-<owner>` placeholder in `Authorization`;
  the gateway swaps it for that owner's PAT.
- no owner context (`/user/repos`, `gh repo list`, …): the plain `gh` token.
- an owner without a usable token, including an unknown `gh` placeholder:
  the plain `gh` token, when configured.

Real tokens never enter the sandbox; the shim only handles public
placeholders. A fine-grained token still needs the organization's approval
policy satisfied, and its repository/permission selection is unchanged.

[Documentation index](README.md) · [Getting started](../README.md)
