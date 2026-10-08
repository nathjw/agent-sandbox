#!/usr/bin/env bash
# apply-egress-masquerade.sh
# ============================================================================
# Rewrites the gateway's NAT/FORWARD path onto the CLI-owned EGRESS NIC, then
# persists it. Runs POST-CLONE (create step `gateway-network`) because the egress NIC does
# not exist at template-build time and its kernel interface name is not
# guaranteed — the template bakes NO `-o ethX` MASQUERADE and this script
# discovers the egress interface by MAC and installs the correct rules.
#
# Positional args (via `sudo bash -c <body> <name> <args>` — see
# ASB-SPEC §guest-channel RootBashScriptInvocation):
#   $1  egress NIC MAC (colon-separated lowercase, e.g. 00:15:5d:01:23:45)
#
# NOTES:
#   * eth0 deprioritization is BAKED into the gateway template's combined
#     /etc/netplan/01-asb-gateway.yaml (use-routes/use-dns false) — this script
#     does NOT touch netplan and runs NO netplan apply (a synchronous apply
#     would tear down the SSH control channel NIC mid-exec anyway).
#   * The egress netplan (static 192.168.64.N/24, metric-50 default route via
#     192.168.64.1) is pushed by the CLI BEFORE this script runs; its
#     route-settle poll happens there.
#   * Squid binds 0.0.0.0:3128 as baked; the INPUT lockdown below confines it
#     to the privnet plane.
# Fail fast: an iptables append failure must abort (the caller asserts the
# exit code — a silent partial ruleset is worse than a failed create step).
set -euo pipefail

EGRESS_MAC="$(printf '%s' "${1:-}" | tr 'A-Z' 'a-z')"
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

# --- Rewrite the NAT/FORWARD path onto the egress interface ----------------
# The template bakes only the INPUT rules (proxy 3128/tcp, dns 53/udp) and NO
# MASQUERADE. Flush any stale POSTROUTING MASQUERADE (defensive — a re-run or an
# older template could carry one) and install MASQUERADE out the egress interface
# plus the privnet<->egress FORWARD pair.
iptables -t nat -F POSTROUTING
iptables -t nat -A POSTROUTING -o "$egress_if" -j MASQUERADE

# Drop any prior privnet/egress FORWARD rules, then add the correct pair. `-C`
# guards keep this idempotent across re-runs.
iptables -C FORWARD -i "$PRIVNET_IF" -o "$egress_if" -j ACCEPT 2>/dev/null \
  || iptables -A FORWARD -i "$PRIVNET_IF" -o "$egress_if" -j ACCEPT
iptables -C FORWARD -i "$egress_if" -o "$PRIVNET_IF" -m state --state RELATED,ESTABLISHED -j ACCEPT 2>/dev/null \
  || iptables -A FORWARD -i "$egress_if" -o "$PRIVNET_IF" -m state --state RELATED,ESTABLISHED -j ACCEPT

# --- DNS-forward block (§gateway DNS gate, 2026-10-07) ----------------------
# The sandbox privnet NIC ACL gates UDP/53 to the gateway only at the L2/L3
# ACL layer for directly-addressed traffic, but a routed flow (sandbox default
# route → gateway → FORWARD privnet→egress → MASQUERADE) reaches ANY external
# resolver — audit-verified (dig @8.8.8.8 from the sandbox answered NOERROR).
# dnsmasq's OWN upstream queries originate locally (OUTPUT chain) and are
# unaffected. Port 53 must therefore never be FORWARDED in either protocol.
# Insert BEFORE the privnet→egress ACCEPT (position matters: the -C-guarded
# ACCEPT may already exist from a prior run, so REJECT rules are inserted at
# the top of FORWARD, and idempotently — dedup via -C first).
for proto in udp tcp; do
  iptables -C FORWARD -i "$PRIVNET_IF" -p "$proto" --dport 53 -j REJECT 2>/dev/null \
    || iptables -I FORWARD 1 -i "$PRIVNET_IF" -p "$proto" --dport 53 -j REJECT
done

# --- Lock down INPUT + FORWARD arriving on the egress NIC (SECURITY) --------
# The template's INPUT chain only ADDS `-i privnet` ACCEPTs on a default-ACCEPT policy, so the
# egress NIC is wide open. Scope a conntrack-based lockdown to THIS NIC (never privnet/loopback/
# eth0-mgmt, which keep hitting the default ACCEPT policy): accept the gateway's own DHCP-client
# replies (UDP 67->68) and any egress-INITIATED return traffic (ESTABLISHED,RELATED), then DROP
# every other inbound. The egress NIC faces the CLI-owned host-only /24 with a static IP, so
# nothing legitimately initiates inbound to it — the DROP is defense-in-depth. `-C` guards keep
# this idempotent; the append order guarantees the two ACCEPTs precede the DROP.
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
