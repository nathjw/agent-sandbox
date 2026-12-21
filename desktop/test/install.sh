#!/usr/bin/env bash
# Run the public installer against an isolated release mirror.
set -euo pipefail
cd "$(dirname "$0")/../.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export HOME="$tmp/test user" XDG_DATA_HOME="$tmp/menu" MIRROR="$tmp"
mkdir -p "$tmp/bin" "$tmp/package/app"
export PATH="$tmp/bin:$PATH"
cat > "$tmp/bin/curl" <<'FETCH'
#!/usr/bin/env bash
set -eu
while [[ "$1" != https:* ]]; do shift; done
case "$1" in
  */latest/download/VERSION) cat "$MIRROR/tag";;
  */download/v*/asb-desktop-*.tar.gz.sha256) cat "$MIRROR/checksum";;
  */download/v*/asb-desktop-*.tar.gz) cp "$MIRROR/archive" "$3";;
  *) exit 1;;
esac
FETCH
chmod +x "$tmp/bin/curl"
release(){
  echo "$1" > "$tmp/tag"
  echo "$1 linux-amd64" > "$tmp/package/BUILD"
  printf '#!/bin/sh\necho %s\n' "$1" > "$tmp/package/app/agent-sandbox"
  cp "$tmp/package/app/agent-sandbox" "$tmp/package/asb"
  echo "icon $1" > "$tmp/package/app/agent-sandbox.png"
  chmod +x "$tmp/package/app/agent-sandbox" "$tmp/package/asb"
  tar -czf "$tmp/archive" -C "$tmp/package" .
  hash=$(sha256sum < "$tmp/archive")
  echo "${hash%% *}  asb-desktop-linux-amd64.tar.gz" > "$tmp/checksum"
}
# Model an already provisioned Ubuntu login. Keep host paths and root
# operations outside the test, including on CI machines with real libvirt.
mkdir -p "$tmp/pool"/{base,sandboxes/.templates,workspaces}
touch "$tmp/kvm"
echo 'ID=ubuntu
VERSION_ID=24.04' > "$tmp/os-release"
sed -e 's|/etc/os-release|$MIRROR/os-release|g' \
    -e 's|/dev/kvm|$MIRROR/kvm|g' \
    -e 's|^POOL_ROOT=.*|POOL_ROOT="$MIRROR/pool"|' \
    -e 's|/sys/kernel/security/apparmor|$MIRROR/no-apparmor|g' install.sh > "$tmp/install.sh"
cat > "$tmp/bin/getent" <<'GETENT'
#!/bin/sh
echo "test:x:1000:1000:test:$HOME:/bin/bash"
GETENT
cat > "$tmp/bin/id" <<'ID'
#!/bin/sh
case "$1" in
  -u) echo 1000 ;;
  -nG) echo 'kvm libvirt' ;;
  *) /usr/bin/id "$@" ;;
esac
ID
printf '#!/bin/sh\necho "install ok installed"\n' > "$tmp/bin/dpkg-query"
printf '#!/bin/sh\nexit 0\n' > "$tmp/bin/virsh"
printf '#!/bin/sh\nexit 1\n' > "$tmp/bin/sudo"
chmod +x "$tmp/bin/"*
release v1.2.3
bash install.sh --desktop-only
cli="$HOME/.local/bin/asb"
test ! -e "$cli"
bash -c "$(cat "$tmp/install.sh")" -- --all
test "$("$cli" version)" = v1.2.3
launch="$HOME/.local/bin/asb-desktop"
test "$("$launch")" = v1.2.3
release v1.3.0
echo corrupt >> "$tmp/archive"
if bash "$tmp/install.sh" --all; then exit 1; fi
test "$("$launch")" = v1.2.3
test "$("$cli" version)" = v1.2.3
release v1.3.0
bash "$tmp/install.sh" --all
bash "$tmp/install.sh" --all
test "$("$cli" version)" = v1.3.0
test "$("$launch")" = v1.3.0
grep -Fx "Icon=$HOME/.asb-desktop/agent-sandbox.png" "$XDG_DATA_HOME/applications/agent-sandbox.desktop"
test "$(cat "$HOME/.asb-desktop/agent-sandbox.png")" = "icon v1.3.0"
test "$(tail -1 "$HOME/.asb-desktop/versions")" = v1.2.3
release v1.2.3
if bash "$tmp/install.sh" --all; then exit 1; fi
test "$("$launch")" = v1.3.0
test "$("$cli" version)" = v1.3.0

# Exercise the macOS launcher layout and version selection without Finder.
cat > "$tmp/bin/uname" <<'UNAME'
#!/bin/sh
if [ "$1" = "-m" ]; then echo arm64; else echo Darwin; fi
UNAME
printf '#!/bin/sh\necho 1\n' > "$tmp/bin/sysctl"
touch "$tmp/bin/qemu-img" "$tmp/bin/qemu-system-aarch64"
chmod +x "$tmp/bin/"*
export HOME="$tmp/mac home"
mac="$tmp/package/app/Agent Sandbox.app/Contents"
mkdir -p "$mac/MacOS" "$mac/Resources"
echo "mac icon" > "$mac/Resources/electron.icns"
for version in v1.2.3 v1.3.0; do
  release "$version"
  cp "$tmp/package/asb" "$mac/MacOS/agent-sandbox"
  echo "$version darwin-arm64" > "$tmp/package/BUILD"
  tar -czf "$tmp/archive" -C "$tmp/package" .
  hash=$(sha256sum < "$tmp/archive")
  echo "${hash%% *}  asb-desktop-darwin-arm64.tar.gz" > "$tmp/checksum"
  bash install.sh --all
  test "$("$HOME/.local/bin/asb" version)" = "$version"
  contents="$HOME/Applications/Agent Sandbox.app/Contents"
  cmp "$mac/Resources/electron.icns" "$contents/Resources/AgentSandbox.icns"
  grep -q CFBundleIconFile "$contents/Info.plist"
  test "$("$contents/MacOS/launch")" = "$version"
done
