#!/usr/bin/env bash
# build.sh — build the asb CLI and e2e harness from this checkout.
#
#   ./build.sh
#
# No options: the version is always 0.0.0-dev+<git short SHA> and the binaries
# land in bin/. Go must satisfy the version in go.mod.
set -euo pipefail

die() { echo "build.sh: error: $*" >&2; exit 1; }

[ "$#" -eq 0 ] || die "build.sh takes no arguments"

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
command -v go >/dev/null 2>&1 || die "Go is required; install the version specified in go.mod"

version="0.0.0-dev"
if short="$(git rev-parse --short HEAD 2>/dev/null)" && [ -n "$short" ]; then
    version+="+$short"
    # Uncommitted (or untracked) sources compile into the binary, so the
    # commit alone would overstate what is running.
    if [ -n "$(git status --porcelain 2>/dev/null || true)" ]; then
        version+="-dirty"
    fi
else
    echo "build.sh: warning: no git commit available — stamping $version" >&2
fi

mkdir -p bin
ldflags="-X asb/internal/cli.versionOverride=$version"
go build -ldflags "$ldflags" -o bin/asb ./cmd/asb
go build -ldflags "$ldflags" -o bin/asb-e2e ./cmd/asb-e2e

echo "built bin/asb + bin/asb-e2e ($version)"
./bin/asb version
