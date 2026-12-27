#!/usr/bin/env bash
# Build a credential-free bundle for the guest architecture.
set -euo pipefail
case "${1:-}" in
    amd64|x86_64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) echo "usage: bundle.sh GUEST_ARCH OUTPUT.tar.gz" >&2; exit 2 ;;
esac
out=$(realpath -m "${2:?provide an output path}")
cd "$(dirname "$0")"
revision=$(git rev-parse --short=12 HEAD)
if [[ -n $(git status --porcelain -- .) ]]; then revision+=-dirty; fi
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/resources/bin"
tags=ts_omit_logtail,ts_omit_netlog,ts_omit_udptransport,ts_omit_portmapper
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -mod=readonly -tags "$tags" \
    -buildvcs=false -trimpath -ldflags="-s -w -X main.revision=$revision" \
    -o "$tmp/resources/bin/publisher" .
chmod 755 "$tmp/resources" "$tmp/resources/bin" "$tmp/resources/bin/publisher"
tar -C "$tmp" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -czf "$out" resources
sha256sum "$out"
