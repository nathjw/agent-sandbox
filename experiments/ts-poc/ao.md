# AO Android over private Tailscale HTTPS

Use a separate ASB pair and Tailscale machine name for each AO daemon.
The Android app saves each HTTPS origin as a separate host. Only the phone
and publisher need Tailscale. This guide uses Bash on the Linux ASB host.

```text
AO Android on mobile data
   → Tailscale TCP 443 → managed TLS inside the dedicated ASB sandbox
   → sandbox 127.0.0.1:13882 → reverse SSH opened by ao-bridge on the host
   → one host 127.0.0.1 port
       3011    local AO authenticated secondary
       13011   ssh -L to another machine's 127.0.0.1:3011
```

The two ports illustrate **separate instances**. The host supplies the
destination and expected AO identity. The guest has no LAN grant, SSH
private key or choice of backend. The bridge checks API v1 identity and
the credential-free 401 `BAD_PASSWORD` challenge on every new upstream
socket before passing any client bytes. This rejects AO's unauthenticated
primary even when it has the same host ID. The mobile app still performs
[its own checks and authentication](https://github.com/nathjw/agent-orchestrator/blob/main/docs/security.md#android-connections).
One TLS connection uses one daemon socket for its lifetime. There is no
path prefix, redirect handling, HTTP header rewriting or pooling across clients.

**Trust boundary.** TLS ends in the publisher. Anyone controlling that
guest can read pairing codes, device tokens and content, alter traffic and
use the full authenticated secondary with a stolen token. Treat this VM as
a trusted service. Use an empty workspace, no coding agents or shared
secrets and a dedicated, revocable mobile pairing. The primary stays
local. The secondary sees loopback as the source, so password lockouts
can affect other clients sharing that address. The [test record](results.md#ao-forwarding)
distinguishes mobile browser tests from AO protocol tests.

## 1. Choose the secondary

On the machine running the target daemon, check
[AO's listener configuration](https://github.com/nathjw/agent-orchestrator/blob/main/docs/operations.md).
If disabled, enable the loopback-only secondary. Changing an existing LAN
listener can disconnect other clients, so plan that change separately.

```bash
~/.ao/local-host/ao remote-host status
# Only when disabled
~/.ao/local-host/ao remote-host enable --loopback-only
```

Use the actual secondary port from status. Read the identity directly on
that machine to compare with the bridge probe later.

```bash
curl --noproxy '*' -fsS http://127.0.0.1:3011/api/v1/identity
```

For a remote daemon use an existing trusted loopback tunnel, or run this
on the ASB host in its own terminal. Substitute your verified SSH alias
and the remote secondary port. Use a distinct local port for each tunnel.
Keep the [SSH local forward](https://man.openbsd.org/ssh.1#L) open.

```bash
ssh -NT -o StrictHostKeyChecking=yes -o ForwardAgent=no \
  -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 \
  -o ServerAliveCountMax=3 -L 127.0.0.1:13011:127.0.0.1:3011 user@remote
```

## 2. Prepare the tailnet

Enable MagicDNS and [HTTPS certificates](https://tailscale.com/docs/how-to/set-up-https-certificates).
Approve a unique, non-sensitive machine label per pair. Certificate
Transparency makes the full DNS name public. Access stays private.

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

Create a tagged, non-ephemeral auth key for the new device. Prefer a
single-use, short-lived key. Save it in a mode 0600 file outside the
project and configuration repo. No tailnet API token is needed.

## 3. Build and provision

Start in the ASB repository root with the usual [host prerequisites](../../docs/agent-testing.md)
and Go 1.27.4 available. Build the CLI from this branch. Older CLIs can
ignore the new policy field. Use an absolute path to your private ASB
configuration checkout on `main`. Use the same ASB state and disk roots
for all commands. A separate root needs [subnet and storage planning](README.md#prepare-disposable-resources)
on an existing host.

```bash
OUT="$HOME/.local/share/asb-ao"
CONF="$HOME/.config/asb-ao"
CONFIG_REPO="$HOME/my-asb"
mkdir -p "$HOME/.local/bin"
install -d -m 700 "$CONF" "$OUT"
ASB="$OUT/asb"
BRIDGE="$HOME/.local/bin/ao-bridge"
go build -o "$ASB" ./cmd/asb
cd experiments/ts-poc
go mod download
go mod verify
go build -mod=readonly -o "$BRIDGE" ./cmd/ao-bridge
./bundle.sh x86_64 "$OUT/publisher.tar.gz"   # use aarch64 for an ARM64 guest
```

Run the remaining commands from `experiments/ts-poc`. For each daemon set
a fresh approved label, its host-side port and the path to its auth key.
Use `PORT=13011` for the remote example. Compare the probe output with
the identity on the intended machine. Stop if they differ. Save that
verified ID for restarts. Never refresh the pin automatically.

```bash
NAME=mobile-one
ID="ao-$NAME"
PORT=3011
AUTH_FILE="$CONF/$ID.auth"
HOST_ID=$("$BRIDGE" --port "$PORT" --probe)
printf '%s\n' "$HOST_ID"
```

Review actual relay names for the two peers' regions using the
[DERP map](https://controlplane.tailscale.com/derpmap/default) and gateway
CONNECT names. The Sydney examples below match one lab run. Adjust them
for your location. The generator accepts exact, individual names only
and refuses to overwrite an existing configuration. The CLI installs the
[inspected upgrade policy](../../docs/networking.md#private-tailscale-publisher)
on the pair. No manual Squid change is needed.

```bash
python3 -B ao_config.py "$CONFIG_REPO" "$NAME" derp5e.tailscale.com derp5g.tailscale.com
git -C "$CONFIG_REPO" add "agents/$ID" "harnesses/$ID" "profiles/$ID"
git -C "$CONFIG_REPO" commit -m "Configure $ID" -- "agents/$ID" "harnesses/$ID" "profiles/$ID"
# Set once on a new installation. On a configured host use its normal pull workflow.
# "$ASB" config set "$CONFIG_REPO"
"$ASB" config pull
git init -b main "$OUT/$ID"
git -C "$OUT/$ID" commit --allow-empty -m 'Empty publisher workspace'
(cd "$OUT/$ID" && "$ASB" new --name "$ID" --profile "$ID" --agent "$ID" \
    --diag-capture=false --cpus 2 --memory 3G)
"$ASB" show "$ID"
"$ASB" ssh "$ID"
```

## 4. Pin SSH and start the publisher

Each new publisher clone generates and activates a fresh Ed25519 host key
during ASB bootstrap. The template's shared host key cannot identify a
particular clone. Recreate older pairs before pinning. Use the numeric
management address and ASB identity file printed by `asb ssh` above.

Check the VM and run `ssh-keygen -lf /etc/ssh/asb_publisher_ed25519_key.pub`
on its trusted console. Compare that fingerprint with the candidate below.
ASB's initial management SSH connection alone cannot authenticate this
first fingerprint. Repeat on every recreation, even with retained node
state. Never replace a pin automatically on an address or key change.

```bash
GUEST=MANAGEMENT_IP:22
ASB_KEY="${ASB_STATE_ROOT:-$HOME/.asb}/ssh/id_ed25519"
"$ASB" exec "$ID" -- cat /etc/ssh/asb_publisher_ed25519_key.pub \
  | grep '^ssh-ed25519 ' > "$CONF/$ID.candidate"
ssh-keygen -lf "$CONF/$ID.candidate"
```

After verification, stage the key once and install the guest bundle.
The file contents travel on SSH stdin into private guest tmpfs. The guest
unlinks the input before connecting. The host file remains under your
control. Retained identity and certificates live in `/data/.asb-ao/node`
on the persistent disk. Exclude them from sync, backups and clones.

```bash
mv "$CONF/$ID.candidate" "$CONF/$ID.pub"
SSH_FLAGS=(--guest "$GUEST" --key "$ASB_KEY" --host-key "$CONF/$ID.pub")
"$BRIDGE" "${SSH_FLAGS[@]}" --enrol-file "$AUTH_FILE"
"$ASB" harness "$ID" "$ID" --bundle "$OUT/publisher.tar.gz" --no-tunnel
```

Approve the new device promptly if required. The harness shows a local
liveness URL. Keep it private. Start the bridge in the foreground for
testing, or use the user services below. The bridge must remain running.

```bash
"$BRIDGE" "${SSH_FLAGS[@]}" --port "$PORT" --host-id "$HOST_ID"
```

## 5. Pair Android

In another terminal with `ASB` and `ID` set, wait for readiness and use
the **second line** of the endpoint file as the HTTPS name. Startup
allows 90 seconds for node approval and two minutes for certificate
per certificate attempt. The publisher retries independently of readiness
and rejects any other TLS name before certificate lookup. Verify the device, name and grants in the Tailscale console.

```bash
"$ASB" exec "$ID" -- curl --noproxy '*' -fsS http://127.0.0.1:13881/readyz
"$ASB" exec "$ID" -- cat /data/.asb-ao/node/endpoint
```

1. On the **target daemon machine**, run `~/.ao/local-host/ao remote-host pair`.
2. Connect Android to Tailscale, switch off Wi-Fi and open **Pair a host**
   in [AO Android](https://github.com/nathjw/agent-orchestrator/blob/main/docs/android-release.md#install-pair-and-update).
   Enter a label and `https://FULL_MACHINE_NAME` without a path. Use the
   fresh eight-character code within ten minutes. Never put the code in
   the URL, config or bridge arguments.
3. Check **Verified**, `~/.ao/local-host/ao remote-host devices` and an
   authenticated operation such as opening a session and receiving events.
   Repeat steps 3–5 with a different name, port, SSH pin and pairing code
   for each additional daemon. Reuse the binaries and matching bundle.

## Keep the host connections running

Optional Linux systemd user units supervise the host processes. Install
them once. Stop any foreground bridge before starting its unit. The
configuration file contains the verified pins and paths only. Use
absolute paths and literal values suitable for a systemd environment file.

```bash
mkdir -p "$HOME/.config/systemd/user"
cp ao-bridge@.service ao-tunnel@.service "$HOME/.config/systemd/user/"
systemctl --user daemon-reload
(umask 077
 printf 'GUEST=%s\nASB_KEY=%s\nPORT=%s\nHOST_ID=%s\n' \
   "$GUEST" "$ASB_KEY" "$PORT" "$HOST_ID" > "$CONF/$ID.conf")
```

For a **remote** daemon only, the following unit can own the SSH tunnel.
Use a verified SSH alias with noninteractive authentication. Stop the
foreground `ssh -L` first. Skip this unit for a tunnel managed elsewhere.

```bash
printf 'REMOTE=%s\nREMOTE_PORT=%s\n' user@remote 3011 >> "$CONF/$ID.conf"
systemctl --user enable --now "ao-tunnel@$ID.service"
```

For either type of daemon, start the bridge and check readiness again.

```bash
systemctl --user enable --now "ao-bridge@$ID.service"
systemctl --user status "ao-bridge@$ID.service"
```

User services require an active user manager. For unattended operation
arrange that separately and keep the host awake. They do not boot ASB.
After a pair stop, run `"$ASB" harness "$ID" "$ID" --no-tunnel` to start
the pair and installed publisher. Recheck the management address and pin.
If the address changes, update `GUEST` and restart the bridge. A restart
uses retained state with **no** auth file staged.

## Diagnosis and revocation

- `/livez` checks the process. `/readyz` also requires relay activity,
  certificate readiness and a verified secondary. Both are guest loopback
  checks. Only the phone can verify its full path. For a 503, check the
  bridge probe, SSH pin, exact relay grants, device approval and
  `"$ASB" exec "$ID" -- sudo journalctl -u "asb-harness-$ID" -n 20 --no-pager`.
  Keep the journal private. A failed initial join needs an explicit
  restart. Check for partial state before staging any new key.
- Stop the bridge to disconnect active sessions immediately. Disable any
  supervised bridge or tunnel with `systemctl --user disable --now` and its
  unit name. Stop the pair with `"$ASB" stop "$ID"`. Withdraw peer grants
  and remove the Tailscale device. Revoke the AO device on its daemon,
  revoke unused bootstrap keys and verify the phone loses access.
- For relay changes, stop the host bridge and the guest service with
  `"$ASB" exec "$ID" -- sudo systemctl stop "asb-harness-$ID"`.
  Update both relay fields in the private config, commit and pull, then
  run `"$ASB" config refresh "$ID"` while both VMs run. Verify
  `"$ASB" show "$ID"` before restarting. Stop the pair on any failed
  restriction. A stopped pair with a changed publisher policy refuses
  startup under the previous rules. Recreate the pair to use new rules.
- Never duplicate a node. After loss, revocation or compromise, retire
  the device and pairing, discard its private state and use a fresh
  identity. ASB preserves the workspace disk by default. See
  [lab cleanup](README.md#stop-and-remove) before retiring a test disk.
