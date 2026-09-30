#!/usr/bin/env bash
# apply-egress-masquerade.sh
# ============================================================================
# Rewrites the gateway's NAT/FORWARD path onto the CLI-owned EGRESS NIC, then
# persists it. Runs POST-CLONE (from ConfigureGatewayNetworkStep) because the
# egress NIC does not exist at golden-build time and its kernel interface name
# is not guaranteed — so the golden bakes NO `-o eth0` MASQUERADE and this script
# discovers the egress interface by MAC and installs the correct rules.
#
# Positional args (via `sudo bash -c <body> <name> <args>` — see
# GuestShell.RootBashScriptInvocation):
#   $1  egress NIC MAC (colon-separated lowercase, e.g. 00:15:5d:01:23:45)
#   $2  gateway's own privnet IP (e.g. 10.42.5.2) — Squid is rebound to listen ONLY on this
#       sandbox-facing address (see the http_port rebind below). Optional/empty is tolerated
#       (the rebind is then skipped, leaving Squid on its golden 0.0.0.0 bind).
#
# The privnet interface keeps its stable netplan set-name (`privnet`); the egress
# interface was renamed to `egress` by the egress netplan. We resolve the egress
# interface from its MAC (not its set-name) so this is robust even if the netplan
# rename has not settled yet. eth0 is the mgmt plane only (its ACL blocks non-mgmt
# traffic), so we strip its DHCP default route AND its DHCP-supplied resolver
# entirely — leaving either in place is a black-hole trap (route) or a ~10s lookup
# stall (resolver) whenever eth0's lease is the one consulted.
set -uo pipefail

EGRESS_MAC="$(printf '%s' "${1:-}" | tr 'A-Z' 'a-z')"
GATEWAY_PRIVNET_IP="${2:-}"
PRIVNET_IF="privnet"

if [ -z "$EGRESS_MAC" ]; then
  echo "ERROR: egress NIC MAC (\$1) must be provided" >&2
  exit 2
fi

# --- Resolve the egress interface from its MAC -----------------------------
egress_if=""
for f in /sys/class/net/*/address; do
  if [ "$(tr 'A-Z' 'a-z' <"$f" 2>/dev/null)" = "$EGRESS_MAC" ]; then
    egress_if="$(basename "$(dirname "$f")")"
    break
  fi
done

if [ -z "$egress_if" ]; then
  echo "ERROR: could not find an interface with MAC $EGRESS_MAC" >&2
  echo "--- /sys/class/net addresses ---" >&2
  for f in /sys/class/net/*/address; do echo "$f = $(cat "$f" 2>/dev/null)" >&2; done
  exit 1
fi
echo "egress interface resolved: $egress_if (mac=$EGRESS_MAC)"

# --- Strip eth0 of default route + resolver duties (best-effort) -----------
# eth0 is the mgmt plane only: its ACL blocks non-mgmt traffic, so its DHCP
# default route is a black-hole trap and its DHCP-supplied resolver causes
# ~10s lookup stalls. `use-routes: false` / `use-dns: false` stop eth0 from
# contributing either, leaving the egress NIC's route (metric 50) and the
# public nameservers as the unambiguous default. eth0 KEEPS its DHCP address
# (the multipass control channel rides it) — only routes/DNS are suppressed.
#
# NOTE: we deliberately do NOT `netplan apply` here. eth0 is the very NIC the
# multipass exec control channel rides; a synchronous apply restarts
# systemd-networkd and tears eth0 down mid-exec, hanging this call forever.
# We only WRITE the netplan file and tell the caller (via the
# DEPRIO_APPLY_REQUIRED sentinel below) whether one is now pending — the
# caller (ConfigureGatewayNetworkStep) applies it DETACHED via
# NetplanPusher.ApplyPendingNetplanAndAwaitEgressDefaultRouteAsync, which
# returns before the bounce and then polls for the egress route to settle.
default_nic="$(ip route show default 2>/dev/null | awk '{print $5; exit}')"
if [ -n "${default_nic:-}" ] && [ "$default_nic" != "$egress_if" ]; then
  cat <<DEPRIO | tee /etc/netplan/91-eth0-deprio.yaml >/dev/null
network:
  version: 2
  ethernets:
    ${default_nic}:
      dhcp4: true
      dhcp4-overrides:
        use-routes: false
        use-dns: false
DEPRIO
  chmod 600 /etc/netplan/91-eth0-deprio.yaml 2>/dev/null || true
  # Sentinel: MUST stay in sync with ConfigureGatewayNetworkStep.DeprioApplyRequiredSentinel
  # + DeprioApplyRequiredTrue ("DEPRIO_APPLY_REQUIRED=1") in
  # SbxSandbox/Claude.Sbx.Cli/Steps/Vm/Create/ConfigureGatewayNetworkStep.cs.
  echo "DEPRIO_APPLY_REQUIRED=1"
else
  echo "eth0 deprioritization skipped (default_nic='${default_nic:-<none>}')"
  # Sentinel: MUST stay in sync with ConfigureGatewayNetworkStep.DeprioApplyRequiredSentinel
  # + DeprioApplyRequiredFalse ("DEPRIO_APPLY_REQUIRED=0") in
  # SbxSandbox/Claude.Sbx.Cli/Steps/Vm/Create/ConfigureGatewayNetworkStep.cs.
  echo "DEPRIO_APPLY_REQUIRED=0"
fi

# --- Rewrite the NAT/FORWARD path onto the egress interface ----------------
# The golden bakes only the INPUT rules (proxy 3128/tcp, dns 53/udp) and NO
# MASQUERADE. Flush any stale POSTROUTING MASQUERADE (defensive — a re-run or an
# older golden could carry one) and install MASQUERADE out the egress interface
# plus the privnet<->egress FORWARD pair.
iptables -t nat -F POSTROUTING
iptables -t nat -A POSTROUTING -o "$egress_if" -j MASQUERADE

# Drop any prior privnet/egress FORWARD rules, then add the correct pair. `-C`
# guards keep this idempotent across re-runs.
iptables -C FORWARD -i "$PRIVNET_IF" -o "$egress_if" -j ACCEPT 2>/dev/null \
  || iptables -A FORWARD -i "$PRIVNET_IF" -o "$egress_if" -j ACCEPT
iptables -C FORWARD -i "$egress_if" -o "$PRIVNET_IF" -m state --state RELATED,ESTABLISHED -j ACCEPT 2>/dev/null \
  || iptables -A FORWARD -i "$egress_if" -o "$PRIVNET_IF" -m state --state RELATED,ESTABLISHED -j ACCEPT

# --- Lock down INPUT + FORWARD arriving on the egress NIC (SECURITY) --------
# Under the `external` topology the egress NIC is bridged onto the operator's real corporate LAN
# with a DHCP'd address, so ANY LAN host could otherwise reach the gateway's Squid proxy (:3128)
# or dnsmasq (:53) and use it as an open forward proxy — or route a request for a secret-bound host
# through it. The golden's INPUT chain only ADDS `-i privnet` ACCEPTs on a default-ACCEPT policy, so
# the egress NIC is wide open. Scope a conntrack-based lockdown to THIS NIC (never privnet/loopback/
# eth0-mgmt, which keep hitting the default ACCEPT policy): accept the gateway's own DHCP-client
# replies (UDP 67->68) and any egress-INITIATED return traffic (ESTABLISHED,RELATED), then DROP every
# other LAN-initiated inbound. Harmless under `nat` (that egress NIC faces the CLI-owned host-only
# /24 and takes a static IP, so nothing legitimately initiates inbound to it). `-C` guards keep this
# idempotent; the append order guarantees the two ACCEPTs precede the DROP.
iptables -C INPUT -i "$egress_if" -p udp --sport 67 --dport 68 -j ACCEPT 2>/dev/null \
  || iptables -A INPUT -i "$egress_if" -p udp --sport 67 --dport 68 -j ACCEPT
iptables -C INPUT -i "$egress_if" -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT 2>/dev/null \
  || iptables -A INPUT -i "$egress_if" -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
iptables -C INPUT -i "$egress_if" -j DROP 2>/dev/null \
  || iptables -A INPUT -i "$egress_if" -j DROP

# Defense-in-depth for the default-ACCEPT FORWARD chain: the ACCEPT pair above already permits the
# only legitimate forwarded flows (privnet -> egress, and egress -> privnet return traffic). Drop any
# OTHER packet a LAN host initiates INTO the gateway on the egress NIC so it cannot be forwarded on
# (e.g. onto privnet). Placed AFTER the egress->privnet ESTABLISHED,RELATED ACCEPT so replies survive.
iptables -C FORWARD -i "$egress_if" -j DROP 2>/dev/null \
  || iptables -A FORWARD -i "$egress_if" -j DROP

# Clamp forwarded egress TCP MSS to the path MTU. A no-op when the egress link is
# 1500 (nothing to clamp), essential when it rides a lower-MTU tunnel (e.g. the
# NAT egress's ~1380 SASE tunnel) — without it, forwarded SYNs negotiate an MSS the
# path can't carry and large transfers black-hole instead of fragmenting. `-C`
# guard keeps this idempotent across re-runs.
iptables -t mangle -C FORWARD -o "$egress_if" -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu 2>/dev/null \
  || iptables -t mangle -A FORWARD -o "$egress_if" -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu

# --- Persist so the rules survive reboot -----------------------------------
# runcmd does NOT fire on a clone boot, so the netfilter-persistent unit re-applies
# whatever is saved in /etc/iptables/rules.v4. Save the rewritten ruleset now.
netfilter-persistent save

echo "egress MASQUERADE applied: privnet -> $egress_if (MASQUERADE), persisted"

# --- Rebind Squid to the sandbox-facing privnet address (SECURITY) ----------
# Belt-and-braces for the egress-NIC INPUT DROP above: the golden bakes `http_port 3128 ...`, which
# binds 0.0.0.0 (EVERY interface, including the egress NIC that faces the corporate LAN under the
# `external` topology). Rebind it to the gateway's OWN privnet address so the secret-injecting proxy
# only ever listens on the sandbox-facing interface. The per-sandbox privnet IP is not known at
# golden-build time (it varies with the allocated CIDR octet), so the rebind happens post-clone here.
# Squid is enabled-but-NOT-yet-started at this point (InstallGatewayCaStep issues the first
# `systemctl restart squid` in the next create step), so no reconfigure is needed — the edited file is
# read on first start. The sed matches the bare `3128` binding only, so a re-run (where the line is
# already `<ip>:3128`) is a no-op. The gateway readiness probe curls through the gateway's own address
# (not localhost), so it keeps working against the rebound listener.
if [ -n "$GATEWAY_PRIVNET_IP" ]; then
  sed -i -E "s#^([[:space:]]*)http_port 3128 (ssl-bump.*)#\1http_port ${GATEWAY_PRIVNET_IP}:3128 \2#" /etc/squid/squid.conf
  echo "squid http_port rebound to ${GATEWAY_PRIVNET_IP}:3128 (privnet-only)"
else
  echo "squid http_port rebind skipped (no gateway privnet IP supplied)"
fi
