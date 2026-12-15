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
verify the application's adoption behavior. Existing ASB invocations restart the
service even when no update is requested. Ctrl-C still closes only the tunnel.

## Scheduled Orchestrator updates

Use a stable Orchestrator release with the ASB update protocol, a matching
ASB CLI on the host and a synced Orchestrator manifest with
`"hostSchedule": true`, `release.policy` set to `stable` and
`AO_DAEMON_UPDATE_MODE=asb`. Sign in to GitHub CLI on the **host** as the
sandbox owner. For private releases the task needs that user's GitHub CLI
on PATH and an unlocked credential store with read access to
`nathanw-io/agent-orchestrator`. Use a permanent ASB executable path.
Keep the managed SSH key on the host. No release credentials or additional
outbound access are required inside the VM.

### Windows

In the sandbox owner's usual unelevated PowerShell session run the following.

```powershell
asb harness orchestrator dev --no-tunnel
asb update dev --schedule status
asb update dev --schedule run
```

Task Scheduler runs `asb-update.exe` in the signed-in account with limited
privileges and no console window. Keep it alongside `asb.exe`. Running
`.\install.ps1` updates existing tasks for this installation and keeps
disabled tasks disabled. If you run from the build directory, rerun
`asb update dev --schedule register` after building to switch an existing
task to the background updater.

The task repeats every minute, skips overlaps and catches up after missed
runs. Check the printed task name and last result in Task Scheduler. After
a reboot sign in and start the sandbox normally. For removal run
`asb update dev --schedule remove` as the same user before uninstalling ASB.

### Linux

From the sandbox owner's systemd user session run the same commands.

```sh
asb harness orchestrator dev --no-tunnel
asb update dev --schedule status
asb update dev --schedule run
systemctl --user list-timers 'asb-orchestrator-*'
```

ASB writes a persistent user timer and oneshot service in the user's
systemd configuration directory. The user manager must be running. If
you already use lingering, make sure GitHub CLI credentials are available
in that context. Use `journalctl --user -u NAME.service` with the printed
task name. Run `asb update dev --schedule remove` as the owner to disable
the timer and remove both unit files. ASB does not change lingering.

### Policy and recovery on either host

* Opening the harness registers the task and records the verified daemon
  identity and mode. For an older installation missing this information,
  `--check` remains available. When the daemon is idle, run
  `asb harness orchestrator dev --no-tunnel` once before updating.
  Repeat `asb update dev --schedule register` after moving ASB or
  repairing scheduler access. `--schedule disable` keeps the task definition.
  Disable and remove persist until explicit registration. Deleting the
  sandbox or deploying a local pin removes its task. After recreating the VM,
  launch the harness again to verify the retained pairing and bind the new VM.
* Each run polls the primary guest loopback port over short-lived managed
  SSH. The worker never starts a VM, opens a tunnel or changes firewall
  settings. It checks the release feed every 30 minutes even with the desktop
  closed. Failed checks retry after 15 minutes. **Settings → Remote hosts →
  Check for updates now** queues a fresh lookup for that guest on the next
  scheduler pass, including during retry backoff. It only publishes a result.
  The host still wakes once a minute. Upgrade both ASB and the guest for
  on-demand checks. If a check stays queued, verify the scheduled task.
  The desktop warns after eight hours without a check. Use `--schedule status`
  to inspect the task and `--schedule run` for one foreground pass, including
  pending work.
* **Auto-update when idle** is off by default. **Update now** requests the
  displayed stable release once. Both choices are stored on the paired
  daemon. The host checks the exact published selection again and rejects
  requests older than 24 hours from publication. A newer check is needed
  after expiry. The host CLI's `asb update dev --harness orchestrator` uses
  the same idle gate on managed installs. A busy or unknown guest defers.
  A failed version needs a new manual decision. Local bundles and exact
  release policies do not follow the stable feed. To leave an exact pin,
  change the manifest to stable and run `asb update dev --harness orchestrator --stable`.
  If the version is unchanged, ASB reuses the installed bytes, restarts the
  unit in the requested mode and reconciles the scheduled task.
* **Force update** requires a paired desktop and running guest daemon with
  force support. Confirm the exact host and release only after saving work.
  The restart can interrupt agents, terminals and jobs. This overrides idle
  checks once and preserves the saved policy. On the next scheduled pass,
  ASB acknowledges pickup, skips any remaining busy retry delay and verifies
  the same published release under the deployment lock. Expiry, backup,
  claim, readiness and recovery checks still apply. Older guests keep the
  ordinary idle gate. Older scheduled workers can process the guest's
  pending transaction without reporting pickup or detailed staging errors.
  Upgrade the worker and re-register the schedule for those diagnostics.
* If the host stops after a claim, the next pass checks the saved transaction,
  running executable, backup and paired listener under the deployment lock.
  It can confirm a running candidate or release an interrupted claim on the
  original installation. It never repeats the switch from a poll. An inactive
  original service before backup gets one guarded start attempt. If the
  service remains down, inspect `asb-harness-orchestrator.service` inside the
  original VM and restore the matching identity and service configuration.
  For a pending deployment, inspect the protected backup and use
  `asb update dev --harness orchestrator --resume` to retry the recorded
  candidate, then `asb update dev --schedule run` to reconcile. Never discard
  a pending receipt or replace a database with an incompatible version.
