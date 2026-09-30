# 11 — Configuration Model (ports.json, profiles, dotClaude)

Source: `SbxSandbox/ports.default.json`, `profiles/<name>/{ports.json,profile.json}`,
`NetworkPolicySource.cs`, `HostServiceResolver`, `ConfigurationProvider`, `ClaudeCode/dotClaude/`.

## Three-layer merge (VERIFIED ConfigurationProvider.LoadPortsConfig :21-45)

`ports.default.json` + `profiles/<name>/ports.json` + `local/ports.json` (gitignored) are merged
with the SAME deep-JSON merge as settings (JsonMergeHelper.DeepMerge): base parsed →
`MergeJsonFile(base, profile)` → `MergeJsonFile(result, local)`. Because DeepMerge REPLACES
non-object values wholesale: **an entire `networkAllow` group named in an overlay replaces the
base group's list** (groups are not unioned per-entry), and `hostServices`/`publish`/`hostAccess`
arrays are likewise REPLACED, not concatenated. Profile file resolution: LOCAL profile
`~/.claude-sbx/local/profiles/<name>/ports.json` wins over the built-in
`profiles/<name>/ports.json` when both exist (LocalPortsProfilePath). Missing base file → empty
config. Go: reuse the same deep-merge (13) with these files.

Shape:
```json
{
  "publish": [],                 // docker-backend only — ignore in vm port
  "hostAccess": [],              // DEPRECATED legacy raw-TCP; folded into hostServices as {name:"port<N>", port:N, protocol:"tcp"} with a warn-once
  "hostServices": [              // host.claude-sbx.internal services
    {"name":"sql","port":1433,"protocol":"tcp"}   // protocol: "http"(default)|"tcp"|"udp"
  ],
  "networkAllow": { "group": ["host", "*.host:443", "host:8443"] }   // egress allowlist entries
}
```

Profile manifest `profiles/<name>/profile.json`:
```json
{ "sqlAutoStart": true, "injectGitCredentials": true }
```
- `sqlAutoStart` feeds SQL marker default; `injectGitCredentials=false` filters the
  `github-token` binding out of both global+per-sandbox sets at create AND warm refresh.
- `pentest` profile exists (macOS golden variant is excluded; on Windows the pentest golden
  template is unused — sandbox clones the regular golden; verify whether pentest ports.json still
  applies on Windows).

## hostServices semantics

- All services share hostname `host.claude-sbx.internal` (dnsmasq → 192.168.63.1); distinguished by port.
- `protocol http` (default): via Squid — CLI auto-adds port-scoped allowlist entry
  `host.claude-sbx.internal:<port>`; credential via `vm secret add … --service <name>` (port-scoped injection).
- `protocol tcp|udp`: raw guest→host socket; firewall holes: sandbox Default-Switch lockdown
  (per-port outbound allow to host vNIC IP) + gateway-path hop on claude-egress (NAT: egress-NIC
  rule; external: host-services NIC). Named in create banner + `vm ls` as a real egress exception.
- Direct-path HTTP services should use `direct.host.claude-sbx.internal` (permanently in NO_PROXY).
- Ports and names must be unique. Changes take effect next `vm run` (elevated re-apply).
- Legacy `hostAccess: [{"port": N}]` → `{name:"portN", port:N, protocol:"tcp"}`, warn once.

## dotClaude bundle

`ClaudeCode/dotClaude/`: base `settings.json` (model, permissions, hooks), `profiles/<name>/`
(settings.json, agents/, skills/, commands/), `local/` personal overrides (same structure).
Three-layer merge → `ClaudeConfigBundle` (relative file paths + content hash) → pushed to
`~agent/.claude/` (stage-in-tmp + sudo mv + chown agent). Hash-gated warm push.

## Egress allowlist union (gateway policy)

`DefaultAllowlist.Hosts` ∪ profile+local `networkAllow` ∪ gateway-path hostService entries
(`host.claude-sbx.internal:<port>`) ∪ per-sandbox persisted `state.Allowlist` (`vm gateway allow`)
— dedup + sort + render (05). `vm gateway allow list` annotates each host by source.

## Go notes

- JSON structs are simple; the merge + resolver logic is small. Port `HostServiceResolver`
  (dedupe by name/port, protocol enum, legacy fold) faithfully.
- Keep files at the same locations/shape so existing users' local/ overrides keep working.
