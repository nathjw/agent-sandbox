# 12 — Host-Services DNS, Gateway Probes, Golden Build Sequence (fill-ins for 05/06/09)

Source: `GatewayHostRecordWriter.cs`, `ApplyFirewallStep.cs`, `ConfigureGatewayProxyStep.cs`,
`GatewayReadinessProbe.cs`, `VmGoldenImageBuilder.cs` (build sequence), `SecretBindingOperations.cs`.

## Host-service name records (dnsmasq + /etc/hosts on the gateway)

Pushed in create step 13 (ApplyFirewallStep, VERIFIED :158) and warm refresh, only when host services exist:

- **dnsmasq include** `/etc/dnsmasq.d/host-services.conf` (0644, push-then-restart dnsmasq):
  ```
  no-hosts
  host-record=host.claude-sbx.internal,direct.host.claude-sbx.internal,<sandboxSideHostIp>
  ```
  `no-hosts` is essential: it stops dnsmasq serving /etc/hosts, whose claude-sbx block carries the
  GATEWAY-side address (for Squid) — the sandbox must be answered with the SANDBOX-side address.
- **`/etc/hosts` managed block** on the gateway (marker `# claude-sbx-host-services`; rewrite =
  drop all marker lines + append current): `<gatewaySideHostIp> host.claude-sbx.internal` and
  `<ip> direct.host.claude-sbx.internal` — glibc/Squid consult hosts before DNS, so Squid resolves
  the host-service name to the gateway-side (192.168.63.1) address.
- Two addresses (RESOLVED, ApplyFirewallStep): `sandboxSideHostIp` = the Default-Switch host vNIC
  IP — the address the SANDBOX can reach the host on (raw-socket host services ride the Default
  Switch NIC), answered by dnsmasq. `gatewaySideHostIp` = 192.168.63.1 (egress-NAT host vNIC) —
  what SQUID uses for the gateway→host hop, via the /etc/hosts block (glibc precedes DNS). Both
  names are written for the matching consumer; `no-hosts` keeps the two address planes apart.

## Golden build sequence (`vm build`, also triggered by first `vm new`)

Per golden (sandbox + gateway, optionally pentest — KEEP confirmed in 20):
1. Load persisted build-info set (`~/.claude-sbx/vm-sandboxes/.vm-build-info.json`).
2. Compute current content hash = SHA-256 over EXACTLY `"imageKey=<key>\n" + "<expanded template>"`
   (VERIFIED VmGoldenImageBuilder.ComputeContentHash, :183-197). cpus/mem/disk, role label and CLI
   version are deliberately NOT hash inputs — a CLI upgrade with unchanged template bytes must NOT
   force a multi-minute rebuild (version is stamped into build-info for banners only). Skip when
   hash equal (unless `--force` / selective `--images`).
3. Rebuild under a FRESH per-build suffixed name (`<base>-<6hex>`, VERIFIED :154) — old golden
   deleted by its PREVIOUSLY PERSISTED suffixed name from build-info; build-info persists the new
   suffixed name + hash + timestamp + CLI version. Clone step reads GoldenVmName from build-info,
   not from the base constant.
4. Goldens: sandbox `claude-sbx-golden` 2 cpu / 2G / 15G; gateway `claude-gw-golden` 2 cpu / 2G / 8G
   (VERIFIED SandboxConstants). Presence checks key off the persisted suffixed name.

## Gateway readiness probe (create + warm run)

Probe curls THROUGH the gateway (from the gateway VM, against its own privnet listener) to an
allowlisted host, with timeout → `GatewayReadinessTimeoutException`. Also `VmConnectivityProbe`
checks the sandbox's egress path. (`GatewayChecks` composes; details in code — port can implement
as: `curl -x http://<gw-privnet-ip>:3128 https://api.anthropic.com -sf -m <n>` from the gateway.)

## Secret merge semantics (create + warm)

- Per-sandbox bindings override global bindings on `(LogicalName, TargetHostPattern, HeaderName)`
  triple; `MergeBindings(sandbox, global)`.
- `FilterGlobalBindingsForManifest`: drops `github-token` when profile `injectGitCredentials=false`;
  explicit per-sandbox github-token binding is ALSO dropped (hard block + warn).
- Global store: `~/.claude-sbx/vm-secrets/` DPAPI files keyed by scope+logical name.
- Preset bindings: `claude` → logical `anthropic-auth-token`, api.anthropic.com, Authorization Bearer.
  `gh` → logical `github-token`: 3 bindings (api.github.com token-scheme; github.com + codeload.github.com
  basic x-access-token). Note CLI surface names are `vm secret add claude|gh` but logical names are
  `anthropic-auth-token` / `github-token`.

## Go notes

- Host-record writer: ~60 lines. Two-address distinction is subtle — keep the no-hosts comment.
- Golden build: with multipass removed, steps become create-base-VM + seed-ISO + boot + wait +
  stop + (differencing disks per clone). Hash inputs identical.

## Gateway readiness probe — exact mechanics (verified)

Poll (1s interval, 30s total deadline, first-failure short-circuit, cheapest-first) on the GATEWAY VM:

1. `sudo systemctl is-active squid` → stdout == `active`
2. `sudo ss -ltn 'sport = :3128'` → stdout contains listening marker
3. `sudo squid -k parse` → exit 0
4. deny-fires probe: `sudo curl -sS -o /dev/null -w '%{http_code}' --max-time 5 -x http://<gatewayIp>:3128 https://probe.invalid/` → stdout == `403`
   (the allowlist deny rule must fire for a non-allowlisted host — proves policy is live end-to-end)

Timeout → `GatewayReadinessTimeoutException` naming the failed check. `vm status` runs the same
list without short-circuit (one row per check). Proxy host passed is the gateway's privnet IP
(10.42.N.2), reached via the rebound privnet-only http_port.
