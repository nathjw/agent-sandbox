#!/usr/bin/env bash
# install.sh — asb installer for Linux hosts (Ubuntu 22.04 / 24.04, KVM + libvirt).
#
# Idempotent: every step is safe to re-run. Run it from your regular account
# (privileged steps go through sudo; everything is provisioned for YOU):
#
#   sudo ./install.sh <path-to-asb>
#   ./install.sh -local              # use bin/asb; build it when missing
#
# <path-to-asb> is a prebuilt linux/amd64 asb binary. Build one from a repo
# checkout:
#   go build -o bin/asb ./cmd/asb                              (on the Linux host)
#   GOOS=linux GOARCH=amd64 go build -o bin/asb ./cmd/asb     (from Windows)
# or download one from https://github.com/agent-sandbox/asb/releases.
#
# What it does, in order:
#   1. verifies the host is Ubuntu (the installer is apt-based)
#   2. apt-installs qemu-system-x86 libvirt-daemon-system virtinst qemu-utils
#      openssh-client git age
#   3. adds the invoking user to the kvm + libvirt groups (/dev/kvm is
#      root:kvm 0660 — membership in libvirt alone does not grant access)
#   4. verifies /dev/kvm exists and is read/writable by the invoking user
#   5. creates the /var/lib/libvirt/asb pool layout (base/,
#      sandboxes/.templates/, workspaces/) owned by the invoking user — the
#      CLI writes its disks there directly; libvirt sorts out qemu's access
#      at VM start
#   6. defines + starts + autostarts the 'asb' dir pool (virsh, qemu:///system)
#   7. teaches the virt-aa-helper AppArmor profile the pool paths (skipped
#      when AppArmor is absent or disabled)
#   8. installs the binary to ~/.local/bin/asb
#   9. warns when no global git identity is set (asb new/sync derive the
#      sandbox's git identity from it and degrade silently without one)
#
# Re-login after the first run: new group memberships (and a just-created
# ~/.local/bin) only apply to login sessions started afterwards.

set -euo pipefail

VIRSH_URI="qemu:///system"
POOL_NAME="asb"
POOL_ROOT="/var/lib/libvirt/asb"
AA_PROFILE="/etc/apparmor.d/usr.lib.libvirt.virt-aa-helper"
PACKAGES=(qemu-system-x86 libvirt-daemon-system virtinst qemu-utils openssh-client git age)

die()  { echo "install.sh: error: $*" >&2; exit 1; }
warn() { echo "install.sh: warning: $*" >&2; }
step() { echo; echo "==> $*"; }

usage() {
    cat <<'EOF'
Usage: ./install.sh -local
       ./install.sh <path-to-asb>

  -local, --local  Install bin/asb from this checkout; run build.sh when missing
  -h, --help      Show this help

Installs KVM/libvirt prerequisites and ~/.local/bin/asb. Privileged steps
use sudo; running the whole installer with sudo also provisions your user.
EOF
}

BIN_SRC=""
LOCAL=0
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
while [ "$#" -gt 0 ]; do
    case "$1" in
        -local|--local|-Local)
            [ -z "$BIN_SRC" ] || die "-local cannot be combined with a binary path"
            LOCAL=1
            ;;
        -h|--help) usage; exit 0 ;;
        -*) die "unknown option: $1 (see --help)" ;;
        *)
            [ "$LOCAL" -eq 0 ] || die "-local cannot be combined with a binary path"
            [ -z "$BIN_SRC" ] || die "expected one binary path (see --help)"
            BIN_SRC="$1"
            ;;
    esac
    shift
done

# Fail fast on a missing binary argument — before any system mutation.
if [ "$LOCAL" -eq 0 ]; then
    [ -n "$BIN_SRC" ] || die "no asb binary given. Usage: ./install.sh -local
  or: sudo ./install.sh <path-to-asb>

  Build one from a repo checkout:
    ./build.sh                                                 (on this Linux host)
    GOOS=linux GOARCH=amd64 go build -o bin/asb ./cmd/asb        (cross-compiling from Windows)
  or download a release binary from https://github.com/agent-sandbox/asb/releases
  and pass its path here."
    [ -f "$BIN_SRC" ] || die "asb binary not found: $BIN_SRC"
fi

# The installer provisions for the INVOKING user (pool ownership, groups,
# binary install). A root login shell hides who that is — refuse.
if [ "$(id -u)" -eq 0 ]; then
    if [ -z "${SUDO_USER:-}" ] || [ "$SUDO_USER" = "root" ]; then
        die "running as root without sudo: this installer must know which user to provision
  for (pool ownership, groups, binary install). Run it from your regular account:

    sudo ./install.sh <path-to-asb>"
    fi
    INVOKING_USER="$SUDO_USER"
    run_root() { "$@"; }
    # sudo retains the caller's cwd, which may be inaccessible to this user.
    run_user() {
        sudo -H -u "$INVOKING_USER" sh -c 'cd "$HOME" && exec "$@"' sh "$@"
    }
else
    command -v sudo >/dev/null 2>&1 || die "sudo is required — the privileged steps run through it"
    INVOKING_USER="$(id -un)"
    run_root() { sudo "$@"; }
    run_user() { "$@"; }
fi
USER_HOME="$(getent passwd "$INVOKING_USER" | cut -d: -f6)"
[ -n "$USER_HOME" ] || die "cannot resolve the home directory of user '$INVOKING_USER'"

if [ "$LOCAL" -eq 1 ]; then
    BIN_SRC="$SCRIPT_DIR/bin/asb"
    if [ ! -f "$BIN_SRC" ]; then
        step "bin/asb missing — building local binaries as '$INVOKING_USER'"
        run_user "$SCRIPT_DIR/build.sh"
    fi
    [ -f "$BIN_SRC" ] || die "local build did not produce $BIN_SRC"
fi

groups_added=0
bin_dir_created=0
apparmor_note="(not reached)"

step "[1/9] checking the distribution"
[ -r /etc/os-release ] || die "cannot read /etc/os-release — this installer supports Ubuntu 22.04 / 24.04 only"
# shellcheck disable=SC1091
. /etc/os-release
if [ "${ID:-}" != "ubuntu" ]; then
    die "unsupported distribution: ${PRETTY_NAME:-${ID:-unknown}}.
  The installer is apt-based and targets Ubuntu 22.04 / 24.04 (KVM + libvirt).
  To use another distribution, port these steps by hand: the apt packages
  (step 2), the kvm/libvirt groups, the $POOL_ROOT dir pool, and the
  virt-aa-helper AppArmor rules."
fi
case "${VERSION_ID:-}" in
    22.04|24.04) echo "Ubuntu ${VERSION_ID} — supported" ;;
    *) warn "Ubuntu version '${VERSION_ID:-unknown}' is untested (tested: 22.04, 24.04) — continuing" ;;
esac
command -v apt-get >/dev/null 2>&1 || die "apt-get not found — this installer requires apt"

step "[2/9] installing packages: ${PACKAGES[*]}"
run_root env DEBIAN_FRONTEND=noninteractive apt-get update \
    || die "apt-get update failed — check network access and apt sources"
if ! run_root env DEBIAN_FRONTEND=noninteractive apt-get install -y "${PACKAGES[@]}"; then
    die "apt-get install failed. If 'age' or 'virtinst' could not be located, the Ubuntu
  'universe' component is likely missing:
    sudo add-apt-repository universe && sudo apt-get update"
fi

step "[3/9] group membership for '$INVOKING_USER' (kvm + libvirt)"
missing_groups=()
for g in kvm libvirt; do
    if ! echo " $(id -nG "$INVOKING_USER") " | grep -q " $g "; then
        missing_groups+=("$g")
    fi
done
if [ "${#missing_groups[@]}" -gt 0 ]; then
    run_root usermod -aG "$(IFS=,; echo "${missing_groups[*]}")" "$INVOKING_USER"
    groups_added=1
    echo "added '$INVOKING_USER' to: ${missing_groups[*]}"
else
    echo "'$INVOKING_USER' is already in kvm + libvirt"
fi

step "[4/9] checking /dev/kvm"
if ! run_root test -e /dev/kvm; then
    die "/dev/kvm does not exist — hardware virtualization is unavailable.
  Enable VT-x/AMD-V in the BIOS/UEFI, or load the module by hand, then re-run:
    sudo modprobe kvm_intel   # Intel
    sudo modprobe kvm_amd     # AMD"
fi
if ! run_user sh -c '[ -r /dev/kvm ] && [ -w /dev/kvm ]'; then
    detail="$(run_root stat -c 'owner=%U:%G mode=%a' /dev/kvm)"
    if [ "$groups_added" -eq 1 ]; then
        die "/dev/kvm is not accessible to '$INVOKING_USER' in this session (it is
  $detail; expected root:kvm 0660). The kvm/libvirt membership added above only
  takes effect on the NEXT login — log out and back in (or: newgrp kvm), then
  re-run this installer to verify."
    fi
    die "/dev/kvm exists but '$INVOKING_USER' cannot read/write it ($detail; expected
  root:kvm 0660). If the group membership is recent, log out and back in, then
  re-run this installer."
fi
echo "/dev/kvm present and accessible to '$INVOKING_USER'"

step "[5/9] creating the $POOL_ROOT pool layout"
# The builder's layout: base/ (the verified cloud image), sandboxes/.templates/
# (template disks + seed ISOs; per-sandbox clones land in sandboxes/<id>/) and
# workspaces/ (workspace disks). Owned by the invoking user — the CLI writes
# disks there directly; libvirt manages qemu's access at VM start.
run_root mkdir -p "$POOL_ROOT/base" "$POOL_ROOT/sandboxes/.templates" "$POOL_ROOT/workspaces"
run_root chown -R "$INVOKING_USER:" "$POOL_ROOT"
echo "$POOL_ROOT/{base,sandboxes/.templates,workspaces} ready (owned by '$INVOKING_USER')"

step "[6/9] libvirt dir pool '$POOL_NAME' ($VIRSH_URI)"
command -v virsh >/dev/null 2>&1 || run_root sh -c 'command -v virsh' >/dev/null 2>&1 \
    || die "virsh not found — the libvirt client tools did not install"
if run_root virsh -c "$VIRSH_URI" pool-info "$POOL_NAME" >/dev/null 2>&1; then
    echo "pool '$POOL_NAME' already defined"
else
    printf '<pool type="dir">\n  <name>%s</name>\n  <target>\n    <path>%s</path>\n  </target>\n</pool>\n' \
        "$POOL_NAME" "$POOL_ROOT" \
        | run_root virsh -c "$VIRSH_URI" pool-define /dev/stdin
    echo "pool '$POOL_NAME' defined"
fi
if [ "$(run_root virsh -c "$VIRSH_URI" pool-info "$POOL_NAME" | awk '/^State:/{print $2}')" = "inactive" ]; then
    run_root virsh -c "$VIRSH_URI" pool-start "$POOL_NAME"
    echo "pool '$POOL_NAME' started"
else
    echo "pool '$POOL_NAME' is active"
fi
run_root virsh -c "$VIRSH_URI" pool-autostart "$POOL_NAME" >/dev/null
echo "pool '$POOL_NAME' autostart on"

step "[7/9] AppArmor: virt-aa-helper pool-path rules"
if [ ! -d /sys/kernel/security/apparmor ]; then
    apparmor_note="skipped (AppArmor not active)"
    echo "$apparmor_note"
elif [ ! -f "$AA_PROFILE" ]; then
    apparmor_note="skipped (no virt-aa-helper profile)"
    echo "$apparmor_note"
elif ! command -v apparmor_parser >/dev/null 2>&1; then
    apparmor_note="skipped (no apparmor_parser)"
    echo "$apparmor_note"
else
    if run_root grep -qF '/var/lib/libvirt/asb/' "$AA_PROFILE"; then
        apparmor_note="pool rules already present, profile reloaded"
        echo "pool rules already present in $AA_PROFILE"
    else
        if [ "$(run_root tail -n 1 "$AA_PROFILE" | tr -d '[:space:]')" = "}" ]; then
            # insert just before the profile's closing brace — rules placed
            # after it would not parse
            run_root sed -i '$i\  /var/lib/libvirt/asb/ r,\n  /var/lib/libvirt/asb/** r,' "$AA_PROFILE"
        else
            # appending to a file whose last line is not the closing brace
            # would leave the rules outside (or after) the profile body and
            # break it — stop loudly instead of corrupting the profile
            die "$AA_PROFILE does not end with its closing brace — insert these
  rules by hand just before the profile's closing brace, then reload with
  'apparmor_parser -r $AA_PROFILE':
    /var/lib/libvirt/asb/ r,
    /var/lib/libvirt/asb/** r,"
        fi
        apparmor_note="pool rules inserted, profile reloaded"
        echo "inserted pool rules into $AA_PROFILE (before the closing brace)"
    fi
    run_root apparmor_parser -r "$AA_PROFILE"
    echo "virt-aa-helper profile reloaded"
fi

step "[8/9] installing the asb binary"
BIN_DIR="$USER_HOME/.local/bin"
[ -d "$BIN_DIR" ] || bin_dir_created=1
run_user mkdir -p "$BIN_DIR"
if [ "$(id -u)" -eq 0 ]; then
    run_root install -o "$INVOKING_USER" -g "$(id -gn "$INVOKING_USER")" -m 0755 "$BIN_SRC" "$BIN_DIR/asb"
else
    install -m 0755 "$BIN_SRC" "$BIN_DIR/asb"
fi
echo "installed $BIN_DIR/asb"
# The default ~/.profile only adds ~/.local/bin to PATH when the dir exists at
# login — point at the export when the rc files know nothing about it.
if ! run_user grep -qs '\.local/bin' "$USER_HOME/.profile" "$USER_HOME/.bashrc"; then
    warn "'$BIN_DIR' is not picked up by '$INVOKING_USER''s shell rc files. Add it:
  export PATH=\"\$HOME/.local/bin:\$PATH\""
fi
if ! run_user "$BIN_DIR/asb" version >/dev/null 2>&1; then
    warn "the installed binary did not answer 'asb version' — is it a linux/amd64 build?"
fi

step "[9/9] git identity"
gname="$(run_user git config --global user.name || true)"
gemail="$(run_user git config --global user.email || true)"
if [ -n "$gname" ] && [ -n "$gemail" ]; then
    echo "global git identity set ($gname <$gemail>)"
else
    warn "no global git identity — 'asb new'/'asb sync' derive the sandbox's git identity
  from it and degrade silently without one. Set it once with:
    git config --global user.name  \"Your Name\"
    git config --global user.email \"you@example.com\""
fi

step "summary"
group_note="already a member"
if [ "$groups_added" -eq 1 ]; then group_note="added this run"; fi
echo "  packages : ${PACKAGES[*]}"
echo "  groups   : $INVOKING_USER in kvm + libvirt ($group_note)"
echo "  /dev/kvm : present, accessible to '$INVOKING_USER'"
echo "  pool     : '$POOL_NAME' (dir) at $POOL_ROOT — defined, active, autostart"
echo "  apparmor : $apparmor_note"
echo "  binary   : $BIN_DIR/asb"
if [ -n "$gname" ] && [ -n "$gemail" ]; then
    echo "  identity : set ($gname <$gemail>)"
else
    echo "  identity : NOT set — see the warning above"
fi
echo
if [ "$groups_added" -eq 1 ]; then
    echo "RE-LOGIN REQUIRED: '$INVOKING_USER' was just added to the kvm/libvirt groups —"
    echo "group membership only applies to login sessions started after the change."
    echo "Log out and back in, then verify with: asb version"
elif [ "$bin_dir_created" -eq 1 ]; then
    echo "NOTE: $BIN_DIR was just created — the default ~/.profile adds it to PATH at"
    echo "login. Re-login, or: export PATH=\"\$HOME/.local/bin:\$PATH\""
else
    echo "verify with: asb version"
fi
echo "next: asb build   # one-time base image + VM templates (also runs on demand via 'asb new')"
