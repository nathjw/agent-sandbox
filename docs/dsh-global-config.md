# Shared persistent DSH configuration

The profile maps `globalAgents.dsh` to an agent definition:

```json
{ "globalAgents": { "dsh": "dsh" } }
```

`agents/dsh/agent.json` has `name: dsh` and `globalConfigHarness: dsh`.
The reference uses `harnesses/dsh/config/` as its only seed and the harness
manifest's `home` as its persistent destination. It does not duplicate the seed
under `agents/`. A definition cannot have both a nonempty agent config seed and
a `globalConfigHarness` reference. The persistent home is a canonical directory
under `/data/.config/harness/`.

ASB prepares that directory as agent-owned mode 0700 and binds
`/home/agent/.dsh` to it. Shells, IDEs and Orchestrator then use the same DSH
home without launcher-specific `DSH_HOME` settings. The Web service can keep its
existing explicit environment setting. Installation stays with `asb harness dsh`;
global configuration provisioning does not install a CLI.

ASB also prepares the directories containing the shared seed, including
`profiles/web`, so DSH can save settings such as the preview acknowledgement.
If the acknowledgement fails on an existing sandbox, update ASB and run
`asb harness dsh <id>` again. The refresh repairs root-owned seed directories
even when the seed is unchanged. No `--reseed` is needed.

On migration, missing files from the old default home are copied into the
persistent directory. Existing destination files win, and the complete original
home is copied to `<persistent-home>/.asb-home-backups/home-<id>` before the link
is installed. The final directory/link swap stays on the VM filesystem; the
backup copy can live on the separate persistent disk. Credentials and sessions are not deleted or overwritten by the
merge. Stop DSH processes using the old home before migration; ASB refuses an
active home, a foreign symlink, a non-directory or nested home paths. A failed
link replacement restores the original directory when possible.

The normal seed policy still applies: files named in the config repository are
updated when that seed changes; other runtime files stay. Changes to the shared
seed or referenced home invalidate the global-agent hash. Warm refresh repairs a
missing default-home link even when the seed is unchanged, and seeds a newly
created persistent destination. It does not reapply unchanged seed files merely
because the VM's default-home link needs repair. Create the same profile after
VM recreation to restore the link to the retained disk.

DSH uses separate Web, ACP and headless profiles. Portable home-wide settings
belong in `cordis.patch.yml`; Web-specific overrides belong in
`profiles/web/cordis.patch.yml`. The public example leaves provider and model
selection to DSH's setup UI and retains telemetry, built-in web-tool and
plugin-tool restrictions. Its trimmed Web preset carries the portable planning
and compaction defaults, without a private gateway, MCP substitute or account
details.

`DSH_TELEMETRY_DISABLED` is a launching-environment setting, not a `.env` key.
The example supplies it in the harness environment and headless launcher.
The Web service retains `danger-full-access` for coding within the VM.
Headless and ACP keep their own launch permission defaults. ASB still enforces
the network boundary independently of those harness permission modes.

After updating ASB and the config repository, `asb config pull` updates the host
seed. The next `asb harness dsh <id> --no-tunnel` or normal warm run applies the
global mapping. Existing live DSH processes retain their loaded home/config;
start a fresh session for verification. DSH's installed version must support the
home-wide patch layer (the validated version is 0.2.2-rc.5).

## Validation

Regression tests cover shared seed/home hashing, conflicting config sources,
invalid destinations, migration with conflicting credentials, session retention,
idempotency, missing-link repair and refusal to migrate an active home. The
migration executable is tested on Linux, matching both providers' Ubuntu guests;
Windows hosts retain platform-independent planner tests.

For a fresh public setup, follow the [DSH walkthrough](harnesses.md). Check the
composed profiles with the installed DSH version before adding custom patches,
and validate a model request separately: composing config does not prove
provider access or credentials. Shared-home support requires a DSH version
with home-wide patches (validated previously with 0.2.2-rc.5).
