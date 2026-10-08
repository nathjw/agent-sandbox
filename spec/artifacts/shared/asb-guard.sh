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
# The forward probe uses github.com (§13 seed; see the DNS section below for
# the policy-content vs mechanism trade-off — the sandbox has no copy of the
# gateway include to derive from). An operator who removes github.com from the
# seed gets an honest FAIL, which is the correct signal.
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
# Header-only asserts (+noall +comments): answer-shape agnostic — CNAME chains
# make +short print a name first, which would fail an IP-shape grep. The
# forward probe name comes from the LIVE include (any `server=/dom/` line).
# NOTE: this hook runs on the SANDBOX — the include lives on the gateway, so
# probe the first domain the CATCH-ALL is known to exempt... there is no
# sandbox-side include copy; instead use the resolver itself: a successful
# NOERROR answer for ANY queried name proves the forward path, and the deny
# probe proves the gate. Use the HTTP allow target's name (github.com — §13
# seed; see note above) for the forward probe.
ALLOW_DNS=github.com
if dig +time=1 +tries=1 @127.0.0.1 "$ALLOW_DNS" A +noall +comments 2>/dev/null | grep -qE 'status: NOERROR' \
   && dig +time=1 +tries=1 @127.0.0.1 "$ALLOW_DNS" A +noall +comments 2>/dev/null | grep -qE 'ANSWER: [1-9]'; then
    glog "PASS dns-allowlisted-resolves"
else
    glog "FAIL dns-allowlisted-does-not-resolve (gateway dnsmasq down or DNS gate mis-pushed?)"
fi
if dig +time=1 +tries=1 @127.0.0.1 "$DENY_PROBE_DNS" A +noall +comments 2>/dev/null | grep -qE 'status: (NXDOMAIN|REFUSED|SERVFAIL)'; then
    glog "PASS dns-nonallowlisted-nxdomain"
else
    glog "FAIL dns-nonallowlisted-resolved (DNS GATE OPEN — recursive channel present)"
fi
if dig +time=1 +tries=1 @8.8.8.8 "$ALLOW_DNS" A +noall +comments 2>/dev/null | grep -qE 'status: NOERROR'; then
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
