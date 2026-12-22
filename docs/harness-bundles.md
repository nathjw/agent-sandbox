# Local harness bundles

`asb harness NAME ID --bundle /path/to/host.tar.gz` installs a host-built service
bundle over the managed SSH connection. The guest needs no repository access.
The manifest opts in with:

```json
"bundle": {
  "root": "/data/.config/harness/example-host",
  "executable": "resources/bin/example-service",
  "verify": "{release}/resources/bin/example-service version"
}
```

`verifyTimeoutSeconds` optionally bounds prerequisite/executable checks from 1
to 600 seconds; omitted or zero keeps the one-minute default. Use a longer bound
when a bundle installs trusted native prerequisites before activation. Verification
failure still leaves the selected service release unchanged.

Archives contain only `resources/`. ASB caches the exact archive by SHA-256,
checks the upload digest, rejects escaping paths/links and special files, stages
an immutable release, runs `verify`, atomically switches `current`, and uses the
ordinary systemd start/health/pairing flow. Verification also confirms the unit's
main process is executing the selected release. Binary contents are not logged.

The legacy VM install stamp is preserved. A separate `harnessBundles` receipt
records the active/previous releases and cached artifact. Normal calls reuse the
installed release; recreated VMs reinstall the cached pin. Missing artifacts fail
with an instruction to deploy one, without fetching a different build.

Optional `resources/asb-bundle.json` metadata uses `formatVersion: 1`, a
`sourceCommit` and a `compatibility` identifier. Builders must change compatibility
when persistent storage changes. For a first transition from a legacy package,
`previousExecutableSHA256` and `previousCompatibility` can identify a verified
previous executable and its storage generation. ASB accepts this claim only when
the actual previous executable digest matches.

`asb harness NAME ID --rollback` switches to the previous release only when the
compatibility identifiers are nonempty and equal. Failed activation restores and
restarts a compatible previous build. With unknown/different compatibility ASB
restores the previous pointer but leaves the service stopped; it never restores
or deletes databases automatically. Schema-changing upgrades require a consistent
backup and an operator-controlled restore plan. `--rollback` cannot combine with
`--bundle`, `--reseed` or `--force-harness-install`.

Keep `KillMode=process` for services which adopt live child sessions after restart.
This option alone does not establish that every application's sessions survive;
verify the application's adoption behavior. Launching a pinned local bundle restarts its system service. Ctrl-C still closes only the tunnel.

## Orchestrator releases

Use an immutable Orchestrator release and matching harness config with `guestService`
enabled. Run `asb harness orchestrator dev` on Windows, Linux or Apple Silicon.
The guest installer selects Linux x64 on x86 guests and Linux ARM64 on
Apple Silicon guests. The ARM64 release must include `ao-daemon-linux-arm64.json`.
Check the guest with `asb exec dev -- uname -m`. For `aarch64`, use
`daemon-linux-arm64` in exact release manifests and `--arch arm64` when
building a private daemon bundle.
The first launch provisions the Linux guest's user service and enables
lingering. The guest needs access to the Orchestrator release assets.
Opening the harness again uses the retained release and pairing state.
A recreated VM relinks that service from the workspace disk.

For existing stable installs, complete any outstanding deployment using the
previous CLI first. Launch when idle. The new CLI removes the old scheduled
task or timer, stops the old system unit and hands the existing data to the
guest installer. The installation and backup paths are under
`/data/.config/harness/orchestrator`. The guest keeps its own release receipt.

Use **Settings → Remote hosts** in Orchestrator to check for releases, update
when idle, cancel a waiting update or install immediately. The daemon also
checks with the desktop closed. Bulk software updates skip Orchestrator.

Explicit local bundles remain pinned to their separate system service.
Use a separate development sandbox for local builds. For an interrupted
pinned deployment, inspect its backup and use
`asb update dev --harness orchestrator --resume` to retry the recorded candidate.
