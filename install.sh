#!/usr/bin/env bash
# install.sh — asb installer for Ubuntu x64 and Apple Silicon macOS.
#
# Idempotent: every step is safe to re-run. Run it from your regular account
# (privileged steps go through sudo; everything is provisioned for YOU):
#
#   ./install.sh
#
# Use --all for the desktop and CLI or --release for just the CLI. Without arguments,
# install this checkout, rebuilding bin/asb when missing or stale.
#
# On Ubuntu, the installer runs these steps in order.
#   0. downloads and verifies a release or builds the local CLI
#   1. verifies the host is Ubuntu (the installer is apt-based)
#   2. apt-installs only the MISSING packages from qemu-system-x86
#      libvirt-daemon-system virtinst qemu-utils openssh-client git age
#   3. adds the invoking user to the kvm + libvirt groups (/dev/kvm is
#      root:kvm 0660 — membership in libvirt alone does not grant access)
#   4. verifies /dev/kvm exists and is read/writable by the invoking user
#   5. creates the /var/lib/libvirt/asb pool layout (base/,
#      sandboxes/.templates/, workspaces/) owned by the invoking user — the
#      CLI writes its disks there directly; libvirt sorts out qemu's access
#      at VM start. Re-runs with the layout in place skip the root calls.
#   6. defines + starts + autostarts the 'asb' dir pool (virsh, qemu:///system;
#      the libvirt group's socket access avoids sudo after re-login)
#   7. teaches the virt-aa-helper AppArmor profile the pool paths (skipped
#      when AppArmor is absent or disabled)
#   8. installs the built binary to ~/.local/bin/asb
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

github_digest() {
    curl -q -fsS --proto '=https' "https://api.github.com/repos/nathjw/agent-sandbox/releases/tags/$1" |
        python3 -I -c '
import json, sys
release = json.load(sys.stdin)
if (release.get("immutable") is not True or release["draft"] is not False
        or release["prerelease"] is not False or release["tag_name"] != sys.argv[1]):
    sys.exit("Expected an immutable stable GitHub release")
asset, = [a for a in release["assets"] if a["name"] == sys.argv[2] and a["state"] == "uploaded"]
print(asset["digest"])
' "$1" "$2"
}

install_macos_launcher() {
  local bundle contents resources icon command_link register
  mkdir -p "$HOME/Applications"
  # Apps indexes the bundle in Applications. Keep its path stable while
  # the managed launcher follows updates and rollbacks in versions.
  bundle="$HOME/Applications/Agent Sandbox.app"
  contents="$scratch/Agent Sandbox.app/Contents"
  mkdir -p "$contents/MacOS" "$contents/Resources"
  cat > "$contents/MacOS/launch" <<'MAC'
#!/bin/bash
exec "$HOME/.asb-desktop/launch"
MAC
  chmod 755 "$contents/MacOS/launch"
  resources="$root/releases/$tag/app/Agent Sandbox.app/Contents/Resources"
  for icon in "$resources/electron.icns" "$resources/agent-sandbox.icns" "$resources/Agent Sandbox.icns"; do
    if [[ -s "$icon" ]]; then
      cp "$icon" "$contents/Resources/AgentSandbox.icns"
      break
    fi
  done
  cat > "$contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>io.nathjw.agent-sandbox.launcher</string>
  <key>CFBundleName</key><string>Agent Sandbox</string>
  <key>CFBundleDisplayName</key><string>Agent Sandbox</string>
  <key>CFBundleVersion</key><string>1</string>
  <key>CFBundleShortVersionString</key><string>1.0</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleExecutable</key><string>launch</string>
  <key>CFBundleIconFile</key><string>AgentSandbox.icns</string>
  <key>LSApplicationCategoryType</key><string>public.app-category.developer-tools</string>
</dict></plist>
PLIST
  # Only migrate symlinks created by the previous installer.
  if [[ -L "$bundle" && "$(readlink "$bundle")" == "$root/Agent Sandbox.app" ]]; then
    unlink "$bundle"
  fi
  if [[ ! -e "$bundle" && ! -L "$bundle" ]]; then
    mv "$scratch/Agent Sandbox.app" "$bundle"
  elif [[ -L "$bundle" || ! -x "$bundle/Contents/MacOS/launch" ]] ||
       ! cmp -s "$contents/Info.plist" "$bundle/Contents/Info.plist" ||
       ! cmp -s "$contents/MacOS/launch" "$bundle/Contents/MacOS/launch"; then
    warn "Leaving existing $bundle untouched. Move it aside and rerun to install the Apps launcher."
    return
  fi
  command_link="$HOME/Applications/Agent Sandbox.command"
  if [[ -L "$command_link" && "$(readlink "$command_link")" == "$root/launch" ]]; then
    unlink "$command_link"
  fi
  register=/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister
  if [[ -x "$register" ]]; then
    "$register" -f "$bundle" || warn "Open $bundle once in Finder to register it."
  fi
  echo "Open Agent Sandbox in Apps or $bundle"
}

# A subshell keeps the installer lock, umask and cleanup trap separate
# from the host installer's staged CLI and package provisioning.
install_desktop() (
umask 077
fail() { echo "Agent Sandbox: $*" >&2; exit 1; }
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) target=linux-amd64; exe=app/agent-sandbox ;;
  Darwin-arm64) target=darwin-arm64; exe='app/Agent Sandbox.app/Contents/MacOS/agent-sandbox' ;;
  *) fail 'Use Linux x64 or a native Apple silicon shell.' ;;
esac
root="$HOME/.asb-desktop"
base=https://github.com/nathjw/agent-sandbox/releases
asset="asb-desktop-$target.tar.gz"
fetch=(curl -q -fsSL --proto '=https' --proto-redir '=https')
tag="$("${fetch[@]}" "$base/latest/download/VERSION")"
stable='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
[[ "$tag" =~ $stable ]] || fail 'Invalid release version.'
mkdir -p "$root/releases" "$HOME/.local/bin"
scratch=$(mktemp -d "$root/.install-XXXXXXXX")
locked=false
cleanup() {
  if $locked; then rmdir "$root/.activate"; fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT
url="$base/download/$tag/$asset"
echo "Downloading Agent Sandbox $tag for $target"
digest=$(github_digest "$tag" "$asset")
expected=$("${fetch[@]}" "$url.sha256")
"${fetch[@]}" "$url" -o "$scratch/archive"
if [[ "$target" == darwin-arm64 ]]; then
  actual=$(shasum -a 256 < "$scratch/archive")
else
  actual=$(sha256sum < "$scratch/archive")
fi
[[ "$digest" == "sha256:${actual%% *}" && "$expected" == "${actual%% *}  $asset" ]] || fail 'SHA-256 mismatch.'
mkdir "$scratch/package"
tar -xzf "$scratch/archive" -C "$scratch/package"
verify() {
  [[ -x "$1/$exe" && -x "$1/asb" && "$(cat "$1/BUILD")" == "$tag $target" ]] || fail 'Invalid desktop package.'
}
verify "$scratch/package"
# Stage the shell CLI from the verified archive, even on a same-tag repair.
# It remains independent of the desktop updater and rollback pointer.
if [[ -n "${1:-}" ]]; then
  cp "$scratch/package/asb" "$1"
fi
# Use a system-managed Chromium helper where user namespaces are restricted.
if [[ "$target" == linux-amd64 && -f "$scratch/package/app/chrome-sandbox" ]]; then
  for helper in /opt/google/chrome/chrome-sandbox /usr/lib/chromium/chrome-sandbox /usr/lib/chromium-browser/chrome-sandbox; do
    if [[ -x "$helper" && "$(stat -Lc '%u:%a' "$helper")" == 0:4755 ]]; then
      ln -sfn "$helper" "$scratch/package/app/chrome-sandbox"
      break
    fi
  done
fi
mkdir "$root/.activate" || fail 'An installation or update is in progress.'
locked=true
old=''
if [[ -f "$root/versions" ]]; then
  read -r old < "$root/versions"
  [[ "$old" =~ $stable ]] || fail 'Invalid installed version.'
  IFS=. read -r a b c <<< "${tag#v}"
  IFS=. read -r x y z <<< "${old#v}"
  (( a > x || (a == x && (b > y || (b == y && c >= z))) )) || fail 'Refusing to downgrade.'
fi
if [[ -e "$root/releases/$tag" ]]; then
  verify "$root/releases/$tag"
else
  mv "$scratch/package" "$root/releases/$tag"
fi
cat > "$scratch/launch" <<'LAUNCH'
#!/usr/bin/env bash
set -eu
root="$HOME/.asb-desktop"
read -r tag < "$root/versions"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 1
app="$root/releases/$tag/app"
export PATH="$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
if [[ "$(uname -s)" == Darwin ]]; then
  exec "$app/Agent Sandbox.app/Contents/MacOS/agent-sandbox"
fi
exec "$app/agent-sandbox"
LAUNCH
chmod 755 "$scratch/launch"
mv -f "$scratch/launch" "$root/launch"
if [[ "$old" != "$tag" ]]; then
  printf '%s\n' "$tag" > "$scratch/versions"
  if [[ -n "$old" ]]; then printf '%s\n' "$old" >> "$scratch/versions"; fi
  mv -f "$scratch/versions" "$root/versions"
fi
ln -sfn "$root/launch" "$HOME/.local/bin/asb-desktop"
if [[ "$target" == darwin-arm64 ]]; then
  install_macos_launcher
else
  menu="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
  mkdir -p "$menu"
  icon=utilities-terminal
  if [[ -s "$root/releases/$tag/app/agent-sandbox.png" ]]; then
    icon="$root/agent-sandbox.png"
    cp "$root/releases/$tag/app/agent-sandbox.png" "$scratch/icon.png"
    mv -f "$scratch/icon.png" "$icon"
  fi
  cat > "$menu/agent-sandbox.desktop" <<ENTRY
[Desktop Entry]
Type=Application
Name=Agent Sandbox
Exec="$root/launch"
Icon=$icon
Terminal=false
Categories=Development;
ENTRY
fi
echo "Installed Agent Sandbox Desktop $tag. Run $HOME/.local/bin/asb-desktop"
)

release=0
combined=0
case "$#:${1:-}" in
    0:) ;;
    1:--release) release=1 ;;
    1:--all) release=1; combined=1 ;;
    1:--desktop-only) install_desktop; exit 0 ;;
    *) die "usage: install.sh [--all | --release | --desktop-only]" ;;
esac

first_setup() {
    if [ "$combined" -eq 1 ]; then
        echo "Open Agent Sandbox to choose your configuration and build VM templates."
    else
        echo "First setup: asb config set nathjw/agent-sandbox-config-example"
    fi
}

download_release() {
    local base=https://github.com/nathjw/agent-sandbox/releases
    local asset="${1:-asb-linux-amd64}" tag url expected actual digest
    local -a fetch=(curl -q -fsSL --proto '=https' --proto-redir '=https')
    tag="$("${fetch[@]}" "$base/latest/download/VERSION")" || die "cannot find the latest stable asb release"
    [[ "$tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || die "invalid release tag"
    url="$base/download/$tag/$asset"
    digest=$(github_digest "$tag" "$asset") || die "cannot verify GitHub release"
    step "downloading asb $tag"
    expected="$("${fetch[@]}" "$url.sha256")" || die "cannot download checksum"
    "${fetch[@]}" "$url" -o "$BIN_SRC" || die "cannot download $asset"
    if [ "$asset" = asb-darwin-arm64 ]; then
        actual="$(shasum -a 256 < "$BIN_SRC")"
    else
        actual="$(sha256sum < "$BIN_SRC")"
    fi
    [ "$digest" = "sha256:${actual%% *}" ] && [ "$expected" = "${actual%% *}  $asset" ] || die "SHA-256 mismatch for $asset"
}

# QEMU runs as the login user. No bridge, system daemon or host firewall
# rules are installed. Stage in the destination directory for atomic updates.
install_macos() {
    [ "$(uname -m)" = arm64 ] || die "macOS requires Apple silicon and a native arm64 shell"
    [ "$(id -u)" -ne 0 ] || die "run as your regular user without sudo"
    [ "$(sysctl -n kern.hv_support)" = 1 ] || die "hardware virtualization is unavailable"
    if ! command -v qemu-system-aarch64 >/dev/null || ! command -v qemu-img >/dev/null; then
        command -v brew >/dev/null || die "install Homebrew and run brew install qemu"
        brew install qemu
    fi
    for tool in qemu-system-aarch64 qemu-img git ssh; do
        command -v "$tool" >/dev/null || die "missing $tool on PATH"
    done
    local dir="$HOME/.local/bin"
    mkdir -p "$dir"
    BIN_SRC="$(mktemp "$dir/.asb-install-XXXXXXXX")"
    trap 'rm -f -- "$BIN_SRC"' EXIT
    if [ "$combined" -eq 1 ]; then
        install_desktop "$BIN_SRC"
    elif [ "$release" -eq 1 ]; then
        download_release asb-darwin-arm64
    else
        local checkout
        checkout="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
        "$checkout/build.sh"
        cp "$checkout/bin/asb" "$BIN_SRC"
    fi
    chmod 0755 "$BIN_SRC"
    "$BIN_SRC" version
    mv -f "$BIN_SRC" "$dir/asb"
    trap - EXIT
    echo "Installed $dir/asb"
    first_setup
    case ":$PATH:" in
        *":$dir:"*) ;;
        *) echo 'Add to your shell profile: export PATH="$HOME/.local/bin:$PATH"' ;;
    esac
}

if [ "$(uname -s)" = Darwin ]; then
    install_macos
    exit 0
fi

# The installer provisions for the INVOKING user (pool ownership, groups,
# binary install). A root login shell hides who that is — refuse.
if [ "$(id -u)" -eq 0 ]; then
    if [ -z "${SUDO_USER:-}" ] || [ "$SUDO_USER" = "root" ]; then
        die "running as root without sudo: this installer must know which user to provision
  for (pool ownership, groups, binary install). Run it from your regular account:

    ./install.sh"
    fi
    INVOKING_USER="$SUDO_USER"
    run_root() { "$@"; }
    # sudo retains the caller's cwd, which may be inaccessible to this user.
    run_user() {
        sudo -H -u "$INVOKING_USER" sh -c 'cd "$HOME" && exec "$@"' sh "$@"
    }
else
    INVOKING_USER="$(id -un)"
    # Lazy: a fully provisioned host needs no privileged step at all, so a
    # missing sudo is only an error when one is actually reached.
    run_root() {
        command -v sudo >/dev/null 2>&1 \
            || die "this step needs root privileges and sudo is not available: $*"
        sudo "$@"
    }
    run_user() { "$@"; }
fi
USER_HOME="$(getent passwd "$INVOKING_USER" | cut -d: -f6)"
[ -n "$USER_HOME" ] || die "cannot resolve the home directory of user '$INVOKING_USER'"

# For local installs rebuild when bin/asb is missing or older than
# anything that ends up in the binary (sources + embedded assets).
bin_is_stale() {
    [ -f "$BIN_SRC" ] || return 0
    local newer
    newer="$(find "$SCRIPT_DIR/cmd" "$SCRIPT_DIR/internal" "$SCRIPT_DIR/assets" \
                  "$SCRIPT_DIR/go.mod" "$SCRIPT_DIR/go.sum" \
                  -newer "$BIN_SRC" -print -quit 2>/dev/null || true)"
    [ -z "$newer" ] || return 0
    newer="$(find "$SCRIPT_DIR" -maxdepth 1 -type f -name '*.go' \
                  -newer "$BIN_SRC" -print -quit 2>/dev/null || true)"
    [ -z "$newer" ] || return 0
    return 1
}

if [ "$release" -eq 1 ]; then
    [ "$(uname -sm)" = "Linux x86_64" ] || die "releases require Linux x64"
    [ "$(id -u)" -ne 0 ] || die "install releases from your regular account without sudo"
    BIN_SRC="$(mktemp)"
    trap 'rm -f -- "$BIN_SRC"' EXIT
    if [ "$combined" -eq 0 ]; then download_release; fi
else
    SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
    BIN_SRC="$SCRIPT_DIR/bin/asb"
    if bin_is_stale; then
        step "building bin/asb as '$INVOKING_USER'"
        run_user "$SCRIPT_DIR/build.sh"
        [ -f "$BIN_SRC" ] || die "build.sh did not produce $BIN_SRC"
    fi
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

step "[2/9] checking packages: ${PACKAGES[*]}"
missing_packages=()
for pkg in "${PACKAGES[@]}"; do
    if ! dpkg-query -W -f='${Status}' "$pkg" 2>/dev/null | grep -q 'install ok installed'; then
        missing_packages+=("$pkg")
    fi
done
if [ "${#missing_packages[@]}" -eq 0 ]; then
    echo "all packages already installed"
else
    echo "installing: ${missing_packages[*]}"
    run_root env DEBIAN_FRONTEND=noninteractive apt-get update \
        || die "apt-get update failed — check network access and apt sources"
    if ! run_root env DEBIAN_FRONTEND=noninteractive apt-get install -y "${missing_packages[@]}"; then
        die "apt-get install failed. If 'age' or 'virtinst' could not be located, the Ubuntu
  'universe' component is likely missing:
    sudo add-apt-repository universe && sudo apt-get update"
    fi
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
if [ ! -e /dev/kvm ]; then
    die "/dev/kvm does not exist — hardware virtualization is unavailable.
  Enable VT-x/AMD-V in the BIOS/UEFI, or load the module by hand, then re-run:
    sudo modprobe kvm_intel   # Intel
    sudo modprobe kvm_amd     # AMD"
fi
# A new login sees freshly assigned groups before this shell does.
if ! run_user sh -c '[ -r /dev/kvm ] && [ -w /dev/kvm ]' &&
   ! run_root runuser -u "$INVOKING_USER" -- sh -c '[ -r /dev/kvm ] && [ -w /dev/kvm ]'; then
    detail="$(stat -c 'owner=%U:%G mode=%a' /dev/kvm)"
    die "/dev/kvm is not accessible to '$INVOKING_USER' ($detail; expected root:kvm 0660)"
fi
echo "/dev/kvm present and accessible to '$INVOKING_USER'"

step "[5/9] checking the $POOL_ROOT pool layout"
# The builder's layout: base/ (the verified cloud image), sandboxes/.templates/
# (template disks + seed ISOs; per-sandbox clones land in sandboxes/<id>/) and
# workspaces/ (workspace disks). Owned by the invoking user — the CLI writes
# disks there directly; libvirt manages qemu's access at VM start.
pool_dirs=("$POOL_ROOT/base" "$POOL_ROOT/sandboxes/.templates" "$POOL_ROOT/workspaces")
pool_ready=1
for d in "${pool_dirs[@]}"; do
    if [ ! -d "$d" ] || [ "$(stat -c '%U' "$d" 2>/dev/null)" != "$INVOKING_USER" ]; then
        pool_ready=0
        break
    fi
done
if [ "$pool_ready" -eq 1 ]; then
    echo "$POOL_ROOT/{base,sandboxes/.templates,workspaces} already ready (owned by '$INVOKING_USER')"
else
    run_root mkdir -p "${pool_dirs[@]}"
    run_root chown -R "$INVOKING_USER:" "$POOL_ROOT"
    echo "$POOL_ROOT/{base,sandboxes/.templates,workspaces} ready (owned by '$INVOKING_USER')"
fi

step "[6/9] libvirt dir pool '$POOL_NAME' ($VIRSH_URI)"
command -v virsh >/dev/null 2>&1 || [ -x /usr/bin/virsh ] \
    || die "virsh not found — the libvirt client tools did not install"
# The libvirt system socket is group-accessible: a re-logged-in libvirt member
# needs no sudo. Fall back to sudo only when this session cannot connect (first
# run, before the group membership applies).
if virsh -c "$VIRSH_URI" uri >/dev/null 2>&1; then
    virsh_system() { virsh -c "$VIRSH_URI" "$@"; }
    echo "using libvirt as '$INVOKING_USER' (no sudo)"
else
    virsh_system() { run_root virsh -c "$VIRSH_URI" "$@"; }
fi
if virsh_system pool-info "$POOL_NAME" >/dev/null 2>&1; then
    echo "pool '$POOL_NAME' already defined"
else
    printf '<pool type="dir">\n  <name>%s</name>\n  <target>\n    <path>%s</path>\n  </target>\n</pool>\n' \
        "$POOL_NAME" "$POOL_ROOT" \
        | virsh_system pool-define /dev/stdin
    echo "pool '$POOL_NAME' defined"
fi
if [ "$(virsh_system pool-info "$POOL_NAME" | awk '/^State:/{print $2}')" = "inactive" ]; then
    virsh_system pool-start "$POOL_NAME"
    echo "pool '$POOL_NAME' started"
else
    echo "pool '$POOL_NAME' is active"
fi
virsh_system pool-autostart "$POOL_NAME" >/dev/null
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
    # The profile is world-readable; the rules are present on every re-run
    # after the first, so no root call (and no reload) is needed.
    if grep -qF '/var/lib/libvirt/asb/' "$AA_PROFILE"; then
        apparmor_note="pool rules already present"
        echo "pool rules already present in $AA_PROFILE"
    else
        if [ "$(tail -n 1 "$AA_PROFILE" | tr -d '[:space:]')" = "}" ]; then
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
        run_root apparmor_parser -r "$AA_PROFILE"
        echo "virt-aa-helper profile reloaded"
    fi
fi

step "[8/9] installing Agent Sandbox"
BIN_DIR="$USER_HOME/.local/bin"
[ -d "$BIN_DIR" ] || bin_dir_created=1
run_user mkdir -p "$BIN_DIR"
if [ "$combined" -eq 1 ]; then install_desktop "$BIN_SRC"; fi
if [ "$(id -u)" -eq 0 ]; then
    run_root install -o "$INVOKING_USER" -g "$(id -gn "$INVOKING_USER")" -m 0755 "$BIN_SRC" "$BIN_DIR/asb"
else
    stage="$(mktemp "$BIN_DIR/.asb-install-XXXXXXXX")"
    if ! install -m 0755 "$BIN_SRC" "$stage" || ! mv -fT "$stage" "$BIN_DIR/asb"; then
        rm -f -- "$stage"
        die "cannot install $BIN_DIR/asb"
    fi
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
first_setup
