#!/usr/bin/env bash
# Install the latest stable desktop and its private CLI under the login user's home.
set -euo pipefail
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
expected=$("${fetch[@]}" "$url.sha256")
"${fetch[@]}" "$url" -o "$scratch/archive"
if [[ "$target" == darwin-arm64 ]]; then
  actual=$(shasum -a 256 < "$scratch/archive")
else
  actual=$(sha256sum < "$scratch/archive")
fi
[[ "$expected" == "${actual%% *}  $asset" ]] || fail 'SHA-256 mismatch.'
mkdir "$scratch/package"
tar -xzf "$scratch/archive" -C "$scratch/package"
verify() {
  [[ -x "$1/$exe" && -x "$1/asb" && "$(cat "$1/BUILD")" == "$tag $target" ]] || fail 'Invalid desktop package.'
}
verify "$scratch/package"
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
  mkdir -p "$HOME/Applications"
  ln -sfn "$root/launch" "$HOME/Applications/Agent Sandbox.command"
  icon="$root/releases/$tag/app/Agent Sandbox.app/Contents/Resources/electron.icns"
  bundle="$root/Agent Sandbox.app"
  if [[ -s "$icon" ]]; then
    mkdir -p "$bundle/Contents/MacOS" "$bundle/Contents/Resources"
    cp "$icon" "$bundle/Contents/Resources/AgentSandbox.icns"
    cp "$root/launch" "$bundle/Contents/MacOS/launch"
    cat > "$bundle/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>io.nathjw.agent-sandbox.launcher</string>
  <key>CFBundleName</key><string>Agent Sandbox</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleExecutable</key><string>launch</string>
  <key>CFBundleIconFile</key><string>AgentSandbox.icns</string>
</dict></plist>
PLIST
    shortcut="$HOME/Applications/Agent Sandbox.app"
    if [[ ! -e "$shortcut" && ! -L "$shortcut" ]]; then
      ln -s "$bundle" "$shortcut"
    fi
  fi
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
echo "Installed Agent Sandbox $tag. Run $HOME/.local/bin/asb-desktop"
