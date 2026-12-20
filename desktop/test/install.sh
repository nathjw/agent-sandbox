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
  */download/v*/asb-desktop-linux-amd64.tar.gz.sha256) cat "$MIRROR/checksum";;
  */download/v*/asb-desktop-linux-amd64.tar.gz) cp "$MIRROR/archive" "$3";;
  *) exit 1;;
esac
FETCH
chmod +x "$tmp/bin/curl"
release(){
  echo "$1" > "$tmp/tag"
  echo "$1 linux-amd64" > "$tmp/package/BUILD"
  printf '#!/bin/sh\necho %s\n' "$1" > "$tmp/package/app/agent-sandbox"
  cp "$tmp/package/app/agent-sandbox" "$tmp/package/asb"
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
test "$(tail -1 "$HOME/.asb-desktop/versions")" = v1.2.3
release v1.2.3
if bash install-desktop.sh; then exit 1; fi
test "$("$launch")" = v1.3.0
