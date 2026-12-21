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
release v1.2.3
bash install-desktop.sh
launch="$HOME/.local/bin/asb-desktop"
test "$("$launch")" = v1.2.3
release v1.3.0
echo corrupt >> "$tmp/archive"
if bash install-desktop.sh; then exit 1; fi
test "$("$launch")" = v1.2.3
release v1.3.0
bash install-desktop.sh
bash install-desktop.sh
test "$("$launch")" = v1.3.0
grep -Fx "Icon=$HOME/.asb-desktop/agent-sandbox.png" "$XDG_DATA_HOME/applications/agent-sandbox.desktop"
test "$(cat "$HOME/.asb-desktop/agent-sandbox.png")" = "icon v1.3.0"
test "$(tail -1 "$HOME/.asb-desktop/versions")" = v1.2.3
release v1.2.3
if bash install-desktop.sh; then exit 1; fi
test "$("$launch")" = v1.3.0

# Exercise the macOS launcher layout and version selection without Finder.
cat > "$tmp/bin/uname" <<'UNAME'
#!/bin/sh
if [ "$1" = "-m" ]; then echo arm64; else echo Darwin; fi
UNAME
chmod +x "$tmp/bin/uname"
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
  bash install-desktop.sh
  contents="$HOME/Applications/Agent Sandbox.app/Contents"
  cmp "$mac/Resources/electron.icns" "$contents/Resources/AgentSandbox.icns"
  grep -q CFBundleIconFile "$contents/Info.plist"
  test "$("$contents/MacOS/launch")" = "$version"
done
