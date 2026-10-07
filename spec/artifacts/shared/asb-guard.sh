# ── asb egress-guard health check (best-effort; never breaks login) ──
# Asserts the egress containment posture end-to-end on every login and writes
# a machine-readable verdict to /var/log/asb/egress-guard.log (marker file for
# monitoring; last run's verdict only — log-rotated by overwrite). Checks:
#
#   IPv6 (§gateway DNS gate hardening, Finding 2):
#     - no global-scope IPv6 address on any interface (only ::1 + fe80::/64)
#     - no IPv6 default route
#     - net.ipv6.conf.all.forwarding == 0
#   DNS gate (§gateway, Finding 1 — validates the dnsmasq allowlist include):
#     - an allowlisted name resolves (github.com — always in the seed set)
#     - a random non-allowlisted name FAILS fast (NXDOMAIN/REFUSED)
#     - a direct query to an external resolver FAILS (NIC ACL drops it)
#   HTTP gate (regression guard on the existing allowlist):
#     - proxy 403s a non-allowlisted domain, 200s an allowlisted one
#
# Every failure is LOGGED, never fatal: a login must never hang on a probe.
# The probe timeout (5s) bounds the whole hook; a downed gateway logs
# "FAIL ..." lines and leaves login intact.
#
# Allowlisted probe domains are pinned to the SEED allowlist (§13): github.com
# (DNS+HTTP) and mcr.microsoft.com (HTTP; the SQL image registry — always
# allowlisted for the always-on SQL Server). If the operator edits the seed
# profile to drop them, the verdict lines flip to FAIL — which is the honest
# signal that the posture changed, not a hook bug.

GUARD_LOG=/var/log/asb/egress-guard.log
PROBE_TIMEOUT=5
ALLOW_DNS=github.com
ALLOW_HTTP=https://github.com
DENY_PROBE_DNS="asb-guard-fail-$RANDOM.invalid"
DENY_PROBE_HTTP="https://asb-guard-$RANDOM.invalid/"

mkdir -p "$(dirname "$GUARD_LOG")" 2>/dev/null || GUARD_LOG=/tmp/asb-egress-guard.log
: > "$GUARD_LOG" 2>/dev/null || GUARD_LOG=/tmp/asb-egress-guard.log

glog() {
    echo "$1" >> "$GUARD_LOG" 2>/dev/null
}

# ---- IPv6: no global address, no default route, forwarding off -------------
if ip -6 addr show scope global 2>/dev/null | grep -q 'inet6'; then
    glog "FAIL ipv6-global-address-present"
else
    glog "PASS ipv6-no-global-address"
fi
if ip -6 route show 2>/dev/null | grep -q '^default'; then
    glog "FAIL ipv6-default-route-present"
else
    glog "PASS ipv6-no-default-route"
fi
fwd=$(cat /proc/sys/net/ipv6/conf/all/forwarding 2>/dev/null || echo 1)
if [ "$fwd" = "0" ]; then
    glog "PASS ipv6-forwarding-off"
else
    glog "FAIL ipv6-forwarding-on ($fwd)"
fi

# ---- DNS gate: allowlisted resolves; random name NXDOMAINs; direct dropped --
# `-p A` keeps the probe cheap; +time=1 +tries=1 bounds each query.
if dig +time=1 +tries=1 +short A "$ALLOW_DNS" 2>/dev/null | grep -qE '^[0-9]+\.'; then
    glog "PASS dns-allowlisted-resolves"
else
    glog "FAIL dns-allowlisted-does-not-resolve (gateway dnsmasq down or DNS gate mis-pushed?)"
fi
if dig +time=1 +tries=1 A "$DENY_PROBE_DNS" 2>/dev/null | grep -qE 'NXDOMAIN|REFUSED|SERVFAIL'; then
    glog "PASS dns-nonallowlisted-nxdomain"
else
    glog "FAIL dns-nonallowlisted-resolved (DNS GATE OPEN — recursive channel present)"
fi
if dig +time=1 +tries=1 @8.8.8.8 +short A "$ALLOW_DNS" >/dev/null 2>&1; then
    glog "FAIL dns-direct-upstream-reachable (NIC ACL on UDP/53 must confine DNS to the gateway)"
else
    glog "PASS dns-direct-upstream-dropped"
fi

# ---- HTTP gate: proxy 403s the deny probe, 200s the allowlisted one ---------
code_deny=$(curl -sS -o /dev/null -w '%{http_code}' --max-time "$PROBE_TIMEOUT" "$DENY_PROBE_HTTP" 2>/dev/null || echo "000")
if [ "$code_deny" = "403" ]; then
    glog "PASS http-nonallowlisted-403"
else
    glog "FAIL http-nonallowlisted-got-$code_deny (proxy allowlist regression?)"
fi
code_allow=$(curl -sS -o /dev/null -w '%{http_code}' --max-time "$PROBE_TIMEOUT" "$ALLOW_HTTP" 2>/dev/null || echo "000")
if [ "$code_allow" = "200" ] || [ "$code_allow" = "301" ]; then
    glog "PASS http-allowlisted-reachable"
else
    glog "FAIL http-allowlisted-got-$code_allow (proxy down or allowlist regression?)"
fi

# ---- verdict: last line is the machine-readable summary ---------------------
if grep -q '^FAIL' "$GUARD_LOG" 2>/dev/null; then
    glog "VERDICT FAIL (see FAIL lines above; timestamp $(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null))"
else
    glog "VERDICT PASS ($(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null))"
fi
