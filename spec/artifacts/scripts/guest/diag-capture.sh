#!/usr/bin/env bash
# asb-diag-capture.sh — bounded guest diagnostic snapshot written to the
# persistent workspace disk (/data/logs/diag). Runs as root from
# asb-diag-capture.timer (boot + periodic). Never prints secrets; every
# section is bounded; the whole run is cheap (nice 10, idle IO class).
#
# Config: /etc/asb/diag.conf (ENABLED / DIR / KEEP). ENABLED is the per-sandbox
# switch consumed here (the timer keeps ticking; a disabled sandbox exits
# immediately, so there is no cost). DIR/KEEP bound the footprint.
#
# Why /data: it is the persistent workspace disk — it survives `asb delete`
# and is re-attached by the next `asb new` (same sandbox id), so the wedged
# boot's evidence is readable after the recreate that restores SSH access.
set -u

CONF=/etc/asb/diag.conf
ENABLED=1
DIR=/data/logs/diag
KEEP=144
# shellcheck disable=SC1090
[ -r "$CONF" ] && . "$CONF"
[ "${ENABLED:-1}" = "1" ] || exit 0

# /data is a separate disk (LABEL=asb-data, nofail). On a HOST RESTART the
# disk is already attached and fstab mounts it early, so the boot capture
# lands on the persistent disk. On a FRESH CLONE the create pipeline attaches
# and mounts it MINUTES after boot (measured 2026-10-23: mounted ~188 s into
# boot — a 120 s wait expired 1 s before the mount and lost the capture). The
# unit carries no start condition (that latched it "skipped"), so this wait is
# the only gate: budget 300 s to clear the create pipeline, then exit 0 and let
# the next timer tick capture.
for _ in $(seq 1 300); do
  mountpoint -q /data && break
  sleep 1
done
mountpoint -q /data || exit 0
[ -w /data ] || exit 0

# An almost-full workspace disk must not be filled by diagnostics (they are
# worthless if they crowd out the agent's workspace).
avail_kb=$(df -Pk /data | awk 'NR==2{print $4}')
[ -n "$avail_kb" ] && [ "$avail_kb" -lt 524288 ] && exit 0

stamp=$(date -u +%Y%m%dT%H%M%SZ)
out="$DIR/$stamp"
tmp="$DIR/.tmp-$stamp-$$"
mkdir -p "$tmp" 2>/dev/null || exit 0

cleanup() { rm -rf "$tmp" 2>/dev/null; }
trap cleanup EXIT

exec >"$tmp/report.txt" 2>&1

section() { printf '\n===== %s =====\n' "$*"; }
run() { printf '\n$ %s\n' "$*"; "$@" 2>&1 || printf '(exit %s)\n' "$?"; }

section "capture header"
echo "captured_at_utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "boot_id=$(cat /proc/sys/kernel/random/boot_id 2>/dev/null)"
echo "uptime=$(cat /proc/uptime 2>/dev/null)"
run uname -a
run cat /proc/cmdline
run hostnamectl
run timedatectl

section "KVP / guest-agent wedge markers (THE guest-IP channel)"
kver=$(uname -r)
echo "running_kernel=$kver"
run ls -l /dev/vmbus
run systemctl is-active hv-kvp-daemon
run systemctl is-enabled hv-kvp-daemon
run systemctl show hv-kvp-daemon -p ActiveState -p SubState -p Result -p NRestarts -p ExecMainStatus -p ExecMainCode -p ConditionResult -p AssertResult -p FragmentPath -p DropInPaths -p InvocationID
run systemctl status hv-kvp-daemon --no-pager --full -l
echo "--- daemon path for the RUNNING kernel ---"
echo "expected: /usr/lib/linux-tools/$kver/hv_kvp_daemon"
if [ -e "/usr/lib/linux-tools/$kver/hv_kvp_daemon" ]; then
  echo "verdict: PRESENT"
else
  echo "verdict: MISSING - the /usr/sbin wrapper exits 2, the unit restarts forever (Restart=always), KVP never registers and Hyper-V reports NO guest IP (Key-Value Pair Exchange: No Contact)"
fi
echo "--- installed kernel cloud-tools coverage (running + every installed kernel) ---"
for k in /boot/vmlinuz-*; do
  [ -e "$k" ] || continue
  kv=${k##*/vmlinuz-}
  if [ -e "/usr/lib/linux-tools/$kv/hv_kvp_daemon" ]; then
    echo "$kv: cloud-tools PRESENT"
  else
    echo "$kv: cloud-tools MISSING"
  fi
done
run ls -la /usr/lib/linux-tools/
echo "--- wrapper probe (only while the unit is down; never touches a live daemon) ---"
if [ -x /usr/sbin/hv_kvp_daemon ] && ! systemctl is-active --quiet hv-kvp-daemon; then
  out_wrap=$(timeout 3 /usr/sbin/hv_kvp_daemon -h 2>&1); rc=$?
  echo "$out_wrap"
  echo "wrapper_exit=$rc"
fi
run lsmod
run journalctl -k -b -n 200 --no-pager
run journalctl -u hv-kvp-daemon -b -n 120 --no-pager
run ls -la /var/lib/hyperv/
echo "--- guest-agent unit for the other provider (harmless when absent) ---"
run systemctl is-active qemu-guest-agent

section "next-boot kernel (the wedge is a NEXT-BOOT failure)"
newest=$(ls -1 /boot/vmlinuz-* 2>/dev/null | sort -V | tail -1 | sed 's|.*/vmlinuz-||')
echo "newest_installed_kernel=$newest"
echo "running_kernel=$kver"
if [ -n "$newest" ] && [ "$newest" != "$kver" ]; then
  if [ -e "/usr/lib/linux-tools/$newest/hv_kvp_daemon" ]; then
    echo "verdict: NEXT BOOT OK ($newest has cloud-tools)"
  else
    echo "verdict: NEXT BOOT WILL WEDGE - $newest is installed but its hv_kvp_daemon is missing; GRUB boots the newest kernel by default"
  fi
fi
run grep -E '^GRUB_DEFAULT|^GRUB_TIMEOUT' /etc/default/grub
run grep -m 8 -E '^menuentry ' /boot/grub/grub.cfg

section "apt / upgrade state (how the kernel drifted)"
run apt-mark showhold
run dpkg-query -W -f='${db:Status-Abbrev} ${binary:Package} ${Version}\n' 'linux-image*' 'linux-virtual*' 'linux-cloud-tools*' 'linux-tools*' 'linux-headers*' 'linux-modules*'
run apt list --upgradable
run tail -n 120 /var/log/apt/history.log
run tail -n 60 /var/log/unattended-upgrades/unattended-upgrades.log
run tail -n 60 /var/log/unattended-upgrades/unattended-upgrades-dpkg.log
run cat /etc/apt/apt.conf.d/20auto-upgrades
run systemctl is-enabled apt-daily.timer apt-daily-upgrade.timer
run ls -la /var/run/reboot-required /var/run/reboot-required.pkgs

section "network / DHCP / DNS (mgmt lease is what asb dials)"
run ip -br addr
run ip route
run ip -4 route show table all
run ip neigh
run cat /etc/resolv.conf
run cat /etc/hosts
run ls -l /etc/netplan
for f in /etc/netplan/*; do [ -f "$f" ] && { echo "--- $f"; cat "$f"; }; done
run ip -s link show dev eth0
run ss -ltn
run systemctl is-active systemd-networkd NetworkManager systemd-resolved ssh

section "guest service health"
run systemctl is-system-running
run systemctl --failed --no-pager
run systemctl list-units --state=running --no-pager
run sshd -T

section "resources"
run df -h / /data
run df -i / /data
run free -m
run nproc
run ps -eo pid,ppid,stat,etime,comm --sort=-etime

section "recent kernel + journal tails"
run dmesg --ctime
run journalctl -b -n 250 --no-pager

section "asb environment (no secrets)"
run ls -la /data /data/logs /data/.config 2>/dev/null
run cat /etc/profile.d/asb-env.sh
run ls -la /etc/systemd/system/asb-* 2>/dev/null

# Atomic publish: a partially written capture is never visible.
sync
mv "$tmp" "$out" || exit 0

# Retention: keep the newest $KEEP captures.
if [ "${KEEP:-0}" -gt 0 ] 2>/dev/null; then
  ls -1d "$DIR"/*/ 2>/dev/null | sort | head -n -"$KEEP" | while read -r old; do
    rm -rf "$old"
  done
fi
