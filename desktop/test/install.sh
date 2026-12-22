#!/usr/bin/env bash
# Run the public installer against an isolated release mirror.
set -euo pipefail
cd "$(dirname "$0")/../.."
native=$(uname -s)
if [[ "$native" == Darwin ]]; then
  # Use a user directory rather than the system's transient /var/folders tree.
  tmp=$(mktemp -d "$HOME/AgentSandboxInstaller.XXXXXXXX")
else
  tmp=$(mktemp -d)
fi
trap 'rm -rf "$tmp"' EXIT
export HOME="$tmp/test user" XDG_DATA_HOME="$tmp/menu" MIRROR="$tmp"
mkdir -p "$tmp/bin" "$tmp/package/app"
export PATH="$tmp/bin:$PATH"
cat > "$tmp/bin/curl" <<'FETCH'
#!/usr/bin/env bash
set -eu
while [[ "$1" != https:* ]]; do shift; done
case "$1" in
  */releases/tags/v*)
    read -r hash name < "$MIRROR/checksum"
    printf '{"tag_name":"%s","draft":false,"prerelease":false,"immutable":true,"assets":[{"name":"%s","state":"uploaded","digest":"sha256:%s"}]}' "$(cat "$MIRROR/tag")" "$name" "$hash";;
  */releases/latest)
    printf '{"immutable":%s,"assets":[{"name":"install.sh","id":7,"state":"uploaded","digest":"sha256:%s"}]}' "${IMMUTABLE:-true}" "$INSTALL_HASH";;
  */releases/assets/7) cat "$MIRROR/install.sh"; exit "${INTERRUPTED:-0}";;
  */latest/download/VERSION) cat "$MIRROR/tag";;
  */download/v*/asb-desktop-*.tar.gz.sha256) cat "$MIRROR/checksum";;
  */download/v*/asb-desktop-*.tar.gz) cp "$MIRROR/archive" "$3";;
  *) exit 1;;
esac
FETCH
chmod +x "$tmp/bin/curl"
release(){
  local target="${2:-linux-amd64}"
  echo "$1" > "$tmp/tag"
  echo "$1 $target" > "$tmp/package/BUILD"
  printf '#!/bin/sh\necho %s\n' "$1" > "$tmp/package/app/agent-sandbox"
  cp "$tmp/package/app/agent-sandbox" "$tmp/package/asb"
  echo "icon $1" > "$tmp/package/app/agent-sandbox.png"
  chmod +x "$tmp/package/app/agent-sandbox" "$tmp/package/asb"
  if [[ "$target" == darwin-arm64 ]]; then
    cp "$tmp/package/asb" "$mac/MacOS/agent-sandbox"
  fi
  tar -czf "$tmp/archive" -C "$tmp/package" .
  hash=$(shasum -a 256 < "$tmp/archive")
  echo "${hash%% *}  asb-desktop-$target.tar.gz" > "$tmp/checksum"
}
if [[ "$native" == Linux ]]; then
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
command=$(sed -n '/^python3 -I -c /,/^.* --all && export PATH=/p' README.md)
test -n "$command"
hash=$(shasum -a 256 < "$tmp/install.sh")
export INSTALL_HASH="${hash%% *}"
if IMMUTABLE=false bash -c "$command"; then exit 1; fi
if INSTALL_HASH=bad bash -c "$command"; then exit 1; fi
if INTERRUPTED=22 bash -c "$command"; then exit 1; fi
test ! -e "$cli"
bash -c "$command"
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
fi

# Exercise the macOS launcher layout on Linux and native registration on macOS.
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
if [[ "$native" == Darwin ]]; then
  cp desktop/out/release-darwin-arm64-*/"app/Agent Sandbox.app/Contents/Resources/electron.icns" "$mac/Resources/"
else
  echo "mac icon" > "$mac/Resources/electron.icns"
fi
bundle="$HOME/Applications/Agent Sandbox.app"
contents="$bundle/Contents"
command_link="$HOME/Applications/Agent Sandbox.command"
root="$HOME/.asb-desktop"
for version in v1.2.3 v1.3.0; do
  release "$version" darwin-arm64
  bash install.sh --all
  test "$("$HOME/.local/bin/asb" version)" = "$version"
  test -d "$bundle"
  test ! -L "$bundle"
  test ! -L "$command_link"
  cmp "$mac/Resources/electron.icns" "$contents/Resources/AgentSandbox.icns"
  grep -q CFBundleIconFile "$contents/Info.plist"
  test "$("$contents/MacOS/launch")" = "$version"
done

if [[ "$native" == Darwin ]]; then
  plutil -lint "$contents/Info.plist"
  if ! swift - "$bundle" <<'SWIFT'
import AppKit
let expected = URL(fileURLWithPath: CommandLine.arguments[1]).resolvingSymlinksInPath()
let id = "io.nathjw.agent-sandbox.launcher"
for _ in 0..<20 {
    let urls = NSWorkspace.shared.urlsForApplications(withBundleIdentifier: id)
    if urls.contains(where: { $0.resolvingSymlinksInPath().path == expected.path }) {
        print("Launch Services found", expected.path)
        exit(0)
    }
    Thread.sleep(forTimeInterval: 0.25)
}
print("Expected", expected.path, "but found", NSWorkspace.shared.urlsForApplications(withBundleIdentifier: id))
exit(1)
SWIFT
  then
    /System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -v -f "$bundle"
    exit 1
  fi
fi

# Recreate both legacy shortcuts and repair them without a release change.
mv "$bundle" "$root/Agent Sandbox.app"
ln -s "$root/Agent Sandbox.app" "$bundle"
ln -s "$root/launch" "$command_link"
bash install.sh --desktop-only
test ! -L "$bundle"
test ! -L "$command_link"
test "$("$contents/MacOS/launch")" = v1.3.0
printf 'v1.2.3\nv1.3.0\n' > "$root/versions"
test "$("$contents/MacOS/launch")" = v1.2.3

# Preserve other apps, custom links and their targets.
echo custom > "$contents/Info.plist"
ln -s "$tmp/unrelated" "$command_link"
bash install.sh --desktop-only
test "$(cat "$contents/Info.plist")" = custom
test "$(readlink "$command_link")" = "$tmp/unrelated"
mv "$bundle" "$tmp/custom.app"
ln -s "$tmp/custom.app" "$bundle"
bash install.sh --desktop-only
test "$(readlink "$bundle")" = "$tmp/custom.app"
test "$(cat "$contents/Info.plist")" = custom

# Older packages may lack an icon. The launcher must still be present.
unlink "$bundle"
unlink "$mac/Resources/electron.icns"
release v1.4.0 darwin-arm64
bash install.sh --desktop-only
test "$("$contents/MacOS/launch")" = v1.4.0
test "$(readlink "$command_link")" = "$tmp/unrelated"
