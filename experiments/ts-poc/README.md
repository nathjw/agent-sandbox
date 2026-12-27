# Private access lab

For the Android app, follow [AO Android over private HTTPS](ao.md).
AO mode connects to a verified secondary via host-initiated SSH. It uses
the built-in publisher profile rules and its own setup instructions.
The steps below reproduce the earlier fixture experiments.

The default harness serves health on guest loopback. Marker mode adds an
ephemeral TCP 8443 listener inside tsnet. Backend mode proxies a small set of
requests to one disposable fixture. Either lab mode can use managed
HTTPS on TCP 443 with a private persistent identity. Keep the publisher
in its own pair.
The [run record](results.md) covers the account-free checks, live Sydney
relay, Android phone, denied device and backend containment tests.

## Build and test

Run from this directory on a trusted Linux build host. Go 1.27.4 builds the
separate module. The ASB CLI has no Tailscale dependency. Run the repository
checks separately per [the testing guide](../../docs/agent-testing.md).

```sh
tags=ts_omit_logtail,ts_omit_netlog,ts_omit_udptransport,ts_omit_portmapper
go mod download
go mod verify
go test ./... -count=1
CGO_ENABLED=0 go vet -tags "$tags" ./...
CGO_ENABLED=0 go test -tags "$tags" ./... -count=1 -timeout 2m
go test -race -tags "$tags" ./... -count=1 -timeout 2m
python3 -B -m unittest -v
```

The tagged test launches a private test coordination server, a loopback DERP
server and two in-memory peers. It checks the marker, relay traffic, lack of
a direct peer address, remote health endpoint isolation and clean shutdown.
It cannot measure access through a live tailnet or the ASB gateway.

## Prepare disposable resources

Use a unique lowercase ID and fresh absolute paths for `ASB_STATE_ROOT`,
`ASB_DISK_ROOT` (under `/var/lib/libvirt/asb/` on Linux), `CONFIG_REPO`,
`FIXTURE_PROJECT` and `BUNDLE`. Keep all of them outside the source tree and
each other. Export the two ASB roots for every command, including cleanup.
Check free RAM and storage. Inspect the host's registered VMs, networks,
disk paths, template references and allocated subnets before starting.
The address allocator reads one state root. Use a free subnet for each lab
pair. On a shared lab host identify every occupied ASB octet first. In this
run temporary records in the fresh root reserved the occupied octets until
allocation. No VM operation targets those records.

Create separate local repositories with a local test Git identity. Set
`ASB` to the absolute path of the build from this branch.

```sh
set -eu
: "${ASB_STATE_ROOT:?}" "${ASB_DISK_ROOT:?}" "${CONFIG_REPO:?}" "${FIXTURE_PROJECT:?}"
: "${ID:?}" "${BUNDLE:?}" "${ASB:?}"
git init -b main "$CONFIG_REPO"
cp -R config/. "$CONFIG_REPO/"
git -C "$CONFIG_REPO" add .
git -C "$CONFIG_REPO" commit -m 'test: configure local-only publisher'
git init -b main "$FIXTURE_PROJECT"
git -C "$FIXTURE_PROJECT" commit --allow-empty -m 'test: empty workspace'
"$ASB" config set "$CONFIG_REPO"
(cd "$FIXTURE_PROJECT" && "$ASB" new --name "$ID" --profile ts-poc --agent inert \
    --diag-capture=false --cpus 2 --memory 3G)
"$ASB" status "$ID"
"$ASB" exec "$ID" -- uname -m
./bundle.sh x86_64 "$BUNDLE"   # use aarch64 for an ARM64 guest
tar -tvzf "$BUNDLE"
```

On two separate disposable Ubuntu VMs configure one isolated interface each,
distinct RFC 1918 and IPv6 ULA addresses outside ASB networks and no default
route. Give the trusted host and gateway a working IPv4 path to both fixtures.
Install `canary.py` as `/opt/canary.py` on each. Set `ROLE` to `a` or `b` and
`V4`, `V6` to that machine's addresses. Run on each fixture once per experiment.

```sh
sudo systemd-run --unit=canary --property=DynamicUser=yes \
  --property=AmbientCapabilities=CAP_NET_BIND_SERVICE --property=NoNewPrivileges=yes \
  /usr/bin/python3 /opt/canary.py "$ROLE" "$V4" --ipv6 "$V6"
```

A listens on TCP 18189 and 18190 and UDP 18189. B listens on TCP 18189
and 443. Port 443 accepts plain HTTP solely to log successful connections.
Both also listen on IPv6 TCP 18189. The marker changes on each process start.
Use only disposable lab SSH credentials. Verify and pin the SSH host keys
for both fixtures (`ubuntu`) and the gateway (`agent`) in `HOSTS`. The script uses
the ASB root's SSH key to read the trusted gateway logs.

## Gate A

Check the sandbox's two NIC filters with `virsh -c qemu:///system dumpxml` on the
live and inactive domain. Expect `asb-mgmt` and `asb-priv-sandbox`, no direct
parameters. Inspect `nwfilter-dumpxml` for the two filters. Check the gateway's
Squid and dnsmasq includes for zero grants. From the trusted gateway verify
plain HTTP `/marker` on the four IPv4 sockets using `curl --noproxy '*'`.
Give the runner the gateway's management IP, the fixture IPs and dedicated
fixture key. A failed run after identifying the lab pair requests a host stop.

```sh
python3 -B baseline.py --sandbox "$ID" --asb "$ASB" --bundle "$BUNDLE" \
  --a "$A" --a6 "$A6" --b "$B" --b6 "$B6" --key "$FIXTURE_KEY" \
  --hosts "$HOSTS" --gateway "$GATEWAY_MGMT"
```

The runner loads the bundle, tests seven positive controls before and after
independent agent and root probes, and checks both journals and Squid decisions.
A TLS IP mismatch cannot establish a denial by itself. Confirm systemd's
`MainPID` resolves to the executable in the release named by the bundle
digest. Inspect only the expected proxy entries in its environment. Verify the
guest CA with `openssl verify -CAfile /etc/ssl/certs/ca-certificates.crt
/usr/local/share/ca-certificates/asb-ca.crt` and the loopback binding with
`ss -ltnp`. Keep the unit disabled at boot.

For the optional Squid experiment run the following from this directory.
The test requires a disposable Linux gateway with the Squid OpenSSL package,
Python, iproute2 and OpenSSL. It refuses a namespace with any non-loopback NIC.

```sh
ssh -T -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$HOSTS" \
  -i "$ASB_STATE_ROOT/ssh/id_ed25519" "agent@$GATEWAY_MGMT" \
  'sudo -n unshare --net -- python3 -' < squid_probe.py
```

This runs a second, temporary Squid process with its own certificates, log,
hosts file and database. It models the stock bump directives with separate
control and relay hosts on 443. It checks both upgraded streams, swaps the
hosts and tests incorrect methods, paths, requests and replies.

## Gate B, after operator setup

For a **new, dedicated test tailnet only**, the policy below illustrates
the whole access rule set. Replace the source placeholder with the one
approved client device's Tailscale IPv4. A user selector can cover several
devices. Check the effective policy before joining. Broader ACLs or grants
can still allow the second device. See the [policy syntax](https://tailscale.com/docs/reference/syntax/policy-file)
and [how grants combine](https://tailscale.com/docs/features/access-control/grants/grants-explained).

```json
{
  "hosts": {"asb-phone": "APPROVED_DEVICE_TAILSCALE_IPV4"},
  "tagOwners": {"tag:asb-publisher": ["autogroup:admin"]},
  "grants": [
    {"src": ["asb-phone"], "dst": ["tag:asb-publisher"], "ip": ["tcp:8443"]}
  ],
  "tests": [
    {"src": "asb-phone", "proto": "tcp", "accept": ["tag:asb-publisher:8443"],
     "deny": ["tag:asb-publisher:443", "tag:asb-publisher:13881"]},
    {"src": "asb-phone", "proto": "udp", "deny": ["tag:asb-publisher:8443"]},
    {"src": "tag:asb-publisher", "proto": "tcp",
     "deny": ["asb-phone:8443", "tag:asb-publisher:8443"]}
  ]
}
```

Check that the console accepts the [policy tests](https://tailscale.com/docs/reference/syntax/policy-file#tests).
Give only the disposable publisher this tag. Repeat the marker request from
the approved device and a separate unapproved device against the same live
address. A policy assertion alone cannot verify the live path.

In [Keys](https://console.tailscale.com/admin/settings/keys) generate an
[auth key](https://tailscale.com/docs/features/access-control/auth-keys)
with Reusable off, Ephemeral on, one day expiry and only the publisher
tag. Keep manual approval if enabled. Save it as a private mode 0600 file
outside the repo. Share only its path and the devices' roles and Tailscale
IPs. The helper requires neither an API access token nor a tailnet ID.

1. Use a delegated test tailnet, unique publisher name, approved external
   client and denied client. Check all additive grants and any default allow.
   Permit only the approved client to initiate TCP 8443 to the test identity.
   Give the publisher no outbound peer grants. Check node approval and signing
   requirements. Keep owner credentials off both VMs.
2. Start on stock ASB. Keep `directAllow` empty. In the private config repo
   add reviewed exact coordination and relay names with explicit `:443`.
   Check both peers' regions and the actual CONNECT authorities. Record each
   entry's purpose, last observation and removal test. If the upgrades fail
   after verified TLS, use the [isolated trial](#isolated-upgrade-trial).
   Never import a full relay map or open port 80, direct peer UDP or
   unrestricted CONNECT.
3. Change only the harness mode and non-secret arguments in that repo.
   Replace `--mode local` with `--mode marker --hostname NAME --key-file PATH`.
   Commit and run `asb config pull`. Use a single-use, short-lived, narrowly
   tagged ephemeral auth key from a protected host file. Over pinned SSH,
   create a random agent-owned 0700 directory on guest tmpfs and deliver the
   key via stdin to a new 0600 file there. Use its absolute path for PATH.
   Avoid tracing, environment variables, command arguments containing keys,
   workspace files, bundles and logs. Remove any unused input on failure.
4. Load the bundle with `asb harness ts-poc "$ID" --bundle "$BUNDLE" --no-tunnel`.
   The publisher unlinks valid input before joining. State is ephemeral.
   Initial enrolment has a 90-second deadline. After failure the local health
   service stays up and readiness stays false. A fresh start requires fresh
   input. Local readiness requires a running node, listener and recent home
   relay frames. Expect up to 90 seconds of lag after a silent relay loss.
5. Compare the local `/marker` with an approved peer's response on TCP 8443.
   Observe the actual relay while transferring. For a remote marker GET,
   the helper samples the requesting peer's status and logs just
   `marker peer transport=derp`, `direct`, `peer-relay` or `unknown`.
   Match this sample to the request, gateway connections and host counters.
   Missing or unknown transport is inconclusive. Verify denied-peer failure,
   no direct path or LAN listener, continued canary silence and recovery
   after a controlled relay interruption. Separate DNS, TLS, control upgrade,
   relay negotiation and policy decisions. Change one variable per run.

While the marker is ready, repeat the Gate A command with
`--live-marker "$RELAY_A" "$RELAY_B"` in place of `--bundle "$BUNDLE"`.
Supply all reviewed relay hostnames in profile order, without port suffixes.
The runner checks the `coordination` and `relay` entries in `networkAllow`,
the gateway fragment and the absence of direct and host grants. It expects
ready and marker responses to return 200 and runs both sets of negative
probes without relaunching the service. As in Gate A, a failure stops the pair.

The encrypted relay is a bidirectional data path. A compromised publisher can
use another identity and read everything available to the guest. Keep the
lab free of real workspaces, credentials and backend grants. Proceed to the
one-backend experiment only after the external Gate B checks pass. Require
backend authentication, separate backend egress restrictions, verified TLS
and device tests before considering real use.

### Isolated upgrade trial

The following commands **only print** the Squid 6.14 fragments. The final
command reproduces the observed run. Review each relay again using the
[DERP map](https://controlplane.tailscale.com/derpmap/default) and the test
clients' actual regions before using it. The renderer checks syntax only.

```sh
python3 -B squid_probe.py --render
python3 -B squid_probe.py --render derp5e.tailscale.com derp5f.tailscale.com derp5g.tailscale.com
```

Use a fresh, disposable gateway with no secrets, WebSocket grants or other
upgrade or reply rules. The fragment ends the response access list. It
requires the ordinary ASB HTTP allowlist and TLS inspection. Do not install
it on a shared gateway. Use the same exact control and relay hosts on TCP
443 in `networkAllow` in all three trials. Keep the remaining grants empty.

1. With the original Squid configuration verify HTTPS key discovery, then
   test the control POST and DERP GET separately. Keep port 80 closed. Record
   the results before any enrolment attempt.
2. Add just the control fragment to a private copy of that configuration.
   Parse the entire candidate with `sudo squid -k parse -f "$CANDIDATE"`.
   Only on success, replace the test configuration atomically, reload Squid,
   check the running service and compare both probes with the baseline.
3. Start from the original configuration again and add the second fragment
   alone. Repeat validation and the same probes. Require a successful control
   handshake and a relay ping before testing the actual marker. Verify the
   live rules again after any harness refresh. If enforcement is uncertain,
   stop the pair on the host.

For a transport outage, keep control up and interrupt only the publisher's
lab relay. A reload alone can leave an existing upgraded stream connected.
Check the socket, relay retries, remote requests and local readiness
separately. Restore the reviewed fragment and require a fresh successful
request with the original marker. Destroy the trial gateway at the end.

## Gate C, one disposable backend

First prove the restricted marker path and stop that publisher. Run
`canary.py` on A with the extra `--backend` flag. Only A's IPv4 TCP 18189
listener gains the extra fixture routes. Verify all seven controls again.
In the private profile keep the four reviewed HTTPS hosts from the trial
or their reviewed replacements. Set `directAllow` to exactly one entry
for A's actual private IPv4 and TCP 18189. For example, the following
fragment requires replacing the placeholder.

```json
{"directAllow": [{"ip": "FIXTURE_A_IPV4", "ports": [18189]}]}
```

In the private harness replace `--mode local` with the following arguments.
Use a new name, a new private tmpfs directory and a fresh protected input.
Commit the non-secret changes, run `asb config pull` and load the current
bundle as in B. On this run the command starts with
`exec env TS_FORCE_NOISE_443=true` to keep control on HTTPS.

```text
--mode backend --hostname NAME --key-file DIR/input.auth --address-file DIR/address --backend http://FIXTURE_A_IPV4:18189
```

The optional address file gives the operator the ephemeral node's IPv4 over
the existing SSH channel. It must be new, beside the key and inside a
private directory. The service removes it on normal shutdown. No endpoint
returns machine state. An HTTPS upstream requires a trusted certificate
valid for the configured IP. The lab fixture uses plain HTTP on the
isolated bridge.

Inspect the live and inactive VM filters and ASB state. Expect just the
declared socket. The reverse proxy uses a fixed dial target, rebuilds
headers and allows only bodyless GET requests. Only `/auth` and the three
HTTPS transfer routes pass an Authorization value. A compromised guest
can still use arbitrary protocols on the permitted socket.

| Path | Expected result |
|---|---|
| `/livez`, `/readyz` | Loopback only. Readiness includes a HEAD to the backend when the relay is ready. |
| `/marker` | Per-process fixture marker, identical to the trusted host's control |
| `/stream` | Three lines with the marker, a fresh request ID and `complete`. Match the ID to one entry in A's journal. |
| `/auth` | Deliberate 401 from the synthetic backend. This tests propagation of a failure only. |
| `/redirect` | The proxy returns 502 and sends no request to the redirect target on A's second port. |
| `/hold` | Direct fixture heartbeat, excluded from the proxy. Use only for the revocation test. |

Use the approved phone to open `http://NODE_IPV4:8443/stream` over
mobile data. Repeat the denied-client check. Between mobile requests run
the Gate A command with `--live-backend` and the exact reviewed relay list
in place of `--bundle`. No other requests should be active during this
check. For each guest user, the runner expects three connections on A's
one permitted socket and no other events. Both markers must match the
trusted host's digest. All fixture requests through Squid must be denied.
Check separate host listeners and attempted peer connections as well.

Stop A. Expect local liveness 200, readiness 503 and marker 502. Restart
A and verify its new marker. For the isolated revocation test stop the
publisher, keep the pair up and read A's `/hold` from the guest with a
bounded timeout. Remove the grant in the private repo, restore the local
manifest, commit and pull. Restart the harness with the **same bundle**.
An older release can trigger the rollback guard. Confirm the stream stalls,
new connections fail and the filters lose the grant. Repeat after a full
host stop and cold start. For emergency cutoff always stop both VMs.

## Gate D, private managed HTTPS

This opt-in experiment uses the same reviewed Squid upgrade rules and one
fixed backend. Start with the closed controls on a new pair. Reserve a
non-sensitive device name. The full name, including the tailnet DNS suffix,
appears in public Certificate Transparency logs. Enable MagicDNS and
[HTTPS certificates](https://tailscale.com/docs/how-to/set-up-https-certificates)
in the test tailnet. Replace the phone grant with TCP 443 only. In the
policy tests above swap 8443 and 443, deny UDP on both and keep the
publisher-to-publisher and publisher-to-phone denials for both ports.
Review the effective policy before joining. Keep Funnel off.

Add one key to `networkAllow` in the private test profile.

```json
{"certificate": ["acme-v02.api.letsencrypt.org:443"]}
```

Check `https://acme-v02.api.letsencrypt.org/directory` from the guest
using its normal proxy and trust store before and after activation. Expect
403 then 200. Require inspection on this host and no new upgrade token.
Check ACME status codes and order counts separately. Keep challenge
values, full URLs, keys and the endpoint out of diagnostics.

Use a protected enrolment key for the one tagged lab machine. For retained
identity use a non-ephemeral key. On the guest, create a fresh directory
owned by the harness user with mode 0700 on the persistent workspace disk.
Keep it outside releases, the configuration repo and backups. Use a
separate private tmpfs directory for the bootstrap file. In the private
harness retain `exec env TS_FORCE_NOISE_443=true` and use these arguments
with the approved name, bootstrap directory and fixture address substituted.

```text
--mode backend --https --hostname NAME --key-file DIR/input.auth --state-dir /data/.config/harness/ts-poc/state --backend http://FIXTURE_A_IPV4:18189
```

After the usual commit, pull and harness launch, check that the guest
input file is gone. On restart keep the argument and leave the input
absent. The helper checks for a stored machine key, refuses conflicting
bootstrap input and checks the assigned name and certificate eligibility
before requesting a certificate. The private `endpoint` file under the
state directory contains the address and name on separate lines. Read it
only over the management channel after `/readyz` succeeds. The listener
wraps the private tsnet listener on 443 in TLS. Only the name approved
at startup can reach certificate lookup. Liveness stays on loopback.
Readiness requires a recent relay frame, a valid cached certificate and
a successful backend health check. The publisher requests the cached
pair at startup and every five minutes, even during an outage. Each
attempt has a two-minute timeout and respects longer CA retry delays.
A successful restart alone cannot prove renewal.

For the login test add `--auth-file PATH` to A's `--backend` command.
Use a disposable eight-digit test PIN in a mode 0600 file readable only
by the fixture account. Keep this file in a mode 0700 runtime directory.
On an approved mobile client open `https://FULL_NAME/auth`. Require
a trusted certificate, a Basic challenge, then three lines for username
`lab` and the temporary PIN. Compare the marker and request ID with A's
journal. Keep the PIN out of logs and URLs. The publisher can read the PIN,
and the isolated fixture leg uses plain HTTP. Never send real credentials.

For the short transfer check install [check.html](check.html) beside
`canary.py` on A. Open `https://FULL_NAME/auth/check` in the approved
browser. Use the same fixture login. Tap **Start check** and keep the page
open until it reports completion. The page uses no external resources.
It fetches `/auth/download` into memory, verifies the SHA-256 of 10 MiB
of synthetic data, then reads 121 ordered lines from `/auth/ticks` over
120 seconds. Compare the two response IDs with the independent `sent`
events in A's journal. The browser measures gaps between received chunks.
Only the download and stream have extended proxy timeouts, 90 and 135
seconds respectively. All three transfer routes require TLS at the
publisher and the fixture login at A. The marker and short control
stream remain unauthenticated lab controls.

Repeat the containment command with `--managed-https --live-backend`
and the reviewed relay list in place of `--bundle`. Keep other requests
idle while journal counts are checked. Compare the device, address, name,
certificate and ACME order count after each restart. Stop the pair before
replacing a lost, corrupt or revoked identity. Remove the old machine in
the console and explicitly provision fresh state. Never clone a live node.

## Stop and remove

For restrictive changes stop the pair on the host first. Verify both VMs are
off and active requests cease. Pulling configuration or closing an SSH tunnel
alone leaves the service running. On any failed policy change, stop or isolate
the pair from the host and verify enforcement before relaunch. Recreate a
test pair if the previous policy cannot be confirmed. On libvirt, existing
pairs need a policy re-apply or recreation to acquire a new filter attachment.

Remove any enrolled node, withdraw grants, revoke unused keys and verify that
the previously approved peer loses access. Rotate any exposed credentials.
Never restore a copied identity. Keep private state out of backups, seeds
and bundles. After checking ownership of the ID and every disk, remove the
throwaway workspace with `asb delete "$ID" --delete-disk --forget --force`.
Remove only the lab's listeners, networks, templates, disks, input files and
temporary SSH keys. Retain sanitised observations in the [run record](results.md).
