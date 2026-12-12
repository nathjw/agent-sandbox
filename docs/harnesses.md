# Service harnesses

A harness runs a sandbox-wide service, such as a browser-based coding agent.
It is separate from the workspace agent launched by `asb run`.

## DSH browser interface

The public [example config](https://github.com/nathjw/agent-sandbox-config-example/tree/main/harnesses/dsh)
supplies a clean DSH harness plus a shared-home agent definition. First install
the example and create the sandbox as in the [walkthrough](../README.md).

For a DeepSeek API key kept on the host, run:

```sh
asb secret add sandbox-demo deepseek --host api.deepseek.com --port 443 --header Authorization --scheme bearer
asb harness dsh sandbox-demo
```

Paste the real API key only into the host's secret prompt. Open the local URL
printed by the harness command. In DSH's **Settings → Models**, configure the
DeepSeek provider with the placeholder `sk-asb-placeholder`, select a model,
then add `/data/workspace/default` as a workspace. The gateway replaces the
outbound Authorization header for `api.deepseek.com` with the stored key.
This uses the public DeepSeek API and requires your own API account/credit.

For DSH's provider setup, see the [upstream user guide](https://github.com/deepseek-ai/deepseek-harness/blob/master/docs/user/guide/index.md).
Other providers need their own allowed destinations and credential bindings.
If you instead save a real key directly in DSH, it lives in the sandbox's
persistent home and is accessible to processes with access to that home.

The harness installs the public `@deepseek-ai/dsh` package, runs its Web profile,
and opens an SSH tunnel from your host. The URL contains an access token:
treat it as a credential. Ctrl-C closes the tunnel; the service continues
running inside the VM. Running the command again restarts the service and
prints a fresh URL. `asb stop sandbox-demo` stops the VM pair.

## Persistent configuration

The example keeps DSH state in `/data/.config/harness/dsh` and maps its CLI home
to that directory with `globalAgents.dsh` and `globalConfigHarness`. Web and
headless launches share provider settings and sessions. It survives VM
recreation while the workspace disk is retained.

The shared `cordis.patch.yml` disables the two telemetry plugins, built-in web
tools and plugin-management tools. `DSH_TELEMETRY_DISABLED=1` is also supplied
by the launchers. The Web seed retains a trimmed standard coding preset with
planning/compaction defaults and those restrictions in its isolated plugin
list. It includes no private services or MCP substitute.

The Web service uses `danger-full-access` for coding inside the VM, matching
the source configuration. ASB's hypervisor and gateway enforce the isolation
and network policy. Headless/ACP retain their own launch permission policy.

Keep credentials, sessions and generated profiles out of the config repo.
Only portable settings belong under `harnesses/dsh/config/`. Shared seed files
are refreshed when changed; restart DSH to load new configuration. See
[shared-home behaviour and migration](dsh-global-config.md).

## Operations

```sh
asb harness dsh sandbox-demo --no-tunnel
asb harness dsh sandbox-demo --force-harness-install
asb exec sandbox-demo -- sudo systemctl stop asb-harness-dsh
```

`--no-tunnel` prints connection instructions and exits. The default tunnel
uses host port 3080 or the next available port. `--force-harness-install`
reruns the install command. `--reseed` reapplies the portable config seed;
review local settings before using it.

For startup failures, inspect the service with
`asb exec sandbox-demo -- sudo journalctl -u asb-harness-dsh --no-pager -n 40`.
The persistent log is `/data/.config/harness/dsh/web.log`; it can contain
tokenized URLs, so redact it before sharing.

## Define another harness

A `harness.json` provides `serve`, `health`, `port`, either `urlPattern` or
`url`, and optional `install`, `home`, `homeEnv`, `logFile`, `env` and `workdir`.
`{port}` is substituted in the serve and health commands. A fixed `url` must
use `http://127.0.0.1:<port>`. Configure the service to bind to guest loopback;
ASB opens an SSH tunnel and rewrites the URL if the preferred host port is in
use. No workspace-specific substitution occurs: select a project inside the
service UI.

For a launcher such as `docker compose up -d` that exits after starting the
service, set `serviceType` to `oneshot`. ASB keeps the systemd unit active after
the command exits and checks the `health` command before opening the tunnel.
Set `skipFirstBoot` when config files under `home` should be seeded once without
the first-boot start, stop and re-seed sequence. Use
`installTimeoutSeconds` and `startupTimeoutSeconds` for large first-time pulls
or slower startup. Defaults are 600 and 60 seconds; maximums are 3600 and 1800
seconds. The install command runs before config seeding, so it should fetch
images or prerequisites without relying on files under `config/`. Put persistent
service data, including any database files and encryption keys, under `/data`.

For host-supplied service artifacts, see [harness bundles](harness-bundles.md).

[Documentation index](README.md) · [Getting started](../README.md)
