# AO Android over Tailscale

With the [tailnet configuration](../../examples/tailnet) on your config
repo’s `main` branch and the one-time prerequisites below in place, run
these commands from any directory on the ASB host.

```sh
asb config pull
asb harness tailnet
```

Keep the command open. ASB prints the **HTTPS address** once the relay,
certificate and authenticated AO secondary are ready. In [AO Android](https://github.com/nathjw/agent-orchestrator/blob/main/docs/android-release.md#install-pair-and-update),
choose **Pair a host** and use that address and a fresh code from
`~/.ao/local-host/ao remote-host pair` on the daemon machine. Connect the
phone to Tailscale, switch off Wi-Fi and check **Verified** and session events.

**Ctrl+C** closes the AO streams and any SSH tunnel opened by ASB. The pair
and enrolled publisher stay running. Run `asb harness tailnet` again to
reconnect. Use `asb stop ao-mobile-link` to power down the example pair.

## Configure once

1. Install an ASB build with the bundled publisher and set your
   [config repo](../../docs/configuration.md). Copy the three directories
   under [examples/tailnet](../../examples/tailnet) into the root of your
   config repo, preserving your other definitions. Commit the four JSON
   files on `main`.
2. Check `~/.ao/local-host/ao remote-host status` on the target machine.
   Use the **authenticated secondary** port. When it is disabled, enable
   it there with `~/.ao/local-host/ao remote-host enable --loopback-only`.
   Changing a LAN listener can disconnect existing clients.
3. Enable MagicDNS and [HTTPS certificates](https://tailscale.com/docs/how-to/set-up-https-certificates).
   Choose a unique, non-sensitive `hostname`. Certificate Transparency
   publishes the full DNS name. Restrict phone access to TCP 443 using
   the [policy below](#tailnet-policy).
4. Save a tagged, non-ephemeral [auth key](https://tailscale.com/docs/features/access-control/auth-keys)
   for that publisher at `~/.asb/tailnet/tailnet.auth` outside Git.
   Use a private directory and mode 0600 on Unix. Prefer a short-lived,
   single-use key. The host environment variable `ASB_TAILNET_AUTH_FILE`
   selects an existing private file. A tailnet API token is unnecessary.
   Remove the host file after successful enrolment.

## Choose one destination

Edit `harnesses/tailnet/harness.json`. The example uses the AO secondary
on the ASB host at `127.0.0.1:3011`. For an **existing** loopback SSH
tunnel set `port` to its local listening port.

```json
{
  "tailnet": {
    "profile": "tailnet",
    "hostname": "mobile-link",
    "port": 3011
  }
}
```

To have ASB **open and close the SSH tunnel** itself, add an SSH alias
and set `port` to the secondary on the remote machine. Configure the alias
with its user and identity in the host SSH config. Verify its host key
and ensure non-interactive login works. ASB uses strict host checking,
disables agent forwarding and binds an ephemeral IPv4 loopback port.

```json
{
  "tailnet": {
    "profile": "tailnet",
    "hostname": "mobile-work",
    "ssh": "workstation",
    "port": 3011
  }
}
```

Each invocation serves one daemon. For a second daemon, copy the harness
to `harnesses/tailnet-work/harness.json`, choose a separate hostname, save
its key as `~/.asb/tailnet/tailnet-work.auth` and run
`asb harness tailnet-work` in another terminal. Share the profile and
inert agent. With `ASB_STATE_ROOT` set, use that directory in place of
`~/.asb`.

## What ASB manages

- ASB probes the identity and 401 `BAD_PASSWORD` challenge before creating
  a VM. It pins the first verified AO host ID to the pair. To require a
  particular identity from the first run, add `"hostId": "EXPECTED_ID"`
  from the daemon’s `/api/v1/identity` response. ASB repeats both checks
  on each connection before passing client bytes. The unauthenticated
  primary fails these checks.
- ASB creates or starts `ao-<hostname>` with an empty workspace and an
  inert agent. The pair is reserved for the publisher. Run other agents
  and manage workspaces on a separate sandbox.
  ASB installs the bundled publisher and records a fresh,
  active Ed25519 SSH host key on every clone. The host opens a pinned
  reverse SSH listener at guest loopback port 13882. The guest has no
  destination selector or host SSH private key.
- The auth key travels over pinned SSH into guest tmpfs on first use.
  The publisher consumes it before contacting Tailscale. Its private
  identity remains under `/data/.asb-ao/node` on the workspace disk.
  Protect that disk and never duplicate a node.
- The guest terminates HTTPS and **can read pairing codes, tokens and
  content**. Keep it dedicated and trusted. ASB excludes shared host
  secrets, Git credentials and agent OAuth logins from this pair.
  [AO authentication](https://github.com/nathjw/agent-orchestrator/blob/main/docs/security.md#android-connections)
  remains in effect. Use a revocable device pairing.

## Tailnet policy

Give the phone permission to connect to the publisher only on TCP 443.
This example is a complete policy for a dedicated test tailnet. Replace the
phone placeholder with its Tailscale IPv4. Review all existing ACLs and
[additive grants](https://tailscale.com/docs/features/access-control/grants/grants-explained)
before adapting it to an existing tailnet. No publisher should initiate
connections to peers. A shared tag gives the phone access to all machines
with that tag. Use different tags for different access groups.

```json
{
  "hosts": {"ao-phone": "PHONE_TAILSCALE_IPV4"},
  "tagOwners": {"tag:asb-publisher": ["autogroup:admin"]},
  "grants": [
    {"src": ["ao-phone"], "dst": ["tag:asb-publisher"], "ip": ["tcp:443"]}
  ],
  "tests": [
    {"src": "ao-phone", "proto": "tcp", "accept": ["tag:asb-publisher:443"],
     "deny": ["tag:asb-publisher:8443", "tag:asb-publisher:13881", "tag:asb-publisher:13882"]},
    {"src": "tag:asb-publisher", "proto": "tcp", "deny": ["ao-phone:443", "tag:asb-publisher:443"]}
  ]
}
```

## Operation and recovery

- If startup fails, check the SSH alias, AO secondary, node approval,
  machine name, HTTPS and relay access. Inspect the guest service with
  `asb exec ao-mobile-link -- sudo journalctl -u asb-harness-tailnet -n 20 --no-pager`.
  Keep logs private. Corrupt or missing retained state requires inspection
  before replacement. ASB never overwrites an existing node with a new key.
- If VM provisioning fails or stops midway, fix the cause, run
  `asb delete ao-mobile-link`, then run `asb harness tailnet` again.
  Ordinary deletion keeps the AO binding and workspace disk. ASB checks
  both VMs are gone, reuses the recorded disk path and pins the new clone.
  Keep the same `ASB_DISK_ROOT`. Using `--forget` removes the binding and
  leaves an unbound disk that ASB refuses to adopt. Restore the matching
  ASB state or choose a new hostname for a separate publisher.
- Keep the `.asb-role` file beside each `ao-*` disk when moving or backing
  it up. It keeps ordinary sandboxes from attaching private publisher
  data after `--forget`. If an older `ao-*` disk lacks both its role file
  and its ASB state, restore its original state before reuse.
- If an upgrade stops midway, rerun `asb harness tailnet` with the same
  CLI build. ASB verifies the embedded publisher and resumes the upgrade
  with the retained node. On failure ASB restores a verified predecessor
  only when both builds declare matching node storage compatibility.
- The [sample profile](../../examples/tailnet/profiles/tailnet/ports.json)
  allows two individually selected Sydney relays. Review reachability
  for your location. For relay changes, close forwarding, stop the guest
  service, update both relay lists and pull. Run
  `asb config refresh ao-mobile-link` while both VMs are running and verify
  `asb show ao-mobile-link` before reopening. A failed policy swap blocks
  startup pending explicit repair. For a stopped pair with stale grants,
  recreate the pair while preserving the workspace disk.
- To revoke access, close forwarding, stop the pair, revoke the AO
  pairing, withdraw the Tailscale grant, remove the device and revoke
  unused keys. ASB preserves the workspace disk by default.
- For source builds, run `go generate ./internal/tailnet` before
  `go build -o asb ./cmd/asb`. Release builds include this step.
  See [test coverage and remaining mobile checks](results.md#ao-forwarding).
