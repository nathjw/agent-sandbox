#!/usr/bin/env bash
# build.sh — build the asb CLI and e2e harness from the repo root.
set -euo pipefail

die() { echo "build.sh: error: $*" >&2; exit 1; }
usage() {
    cat <<'EOF'
Usage: ./build.sh [-version VERSION] [-release] [-test]

  -version, --version VERSION  Set the version (default: 0.0.0-dev+<git short SHA>)
  -release, --release          Trim paths and strip debug symbols
  -test, --test                Run the unit suite before building
  -h, --help                  Show this help

Builds bin/asb and bin/asb-e2e. Go must satisfy the version in go.mod.
EOF
}

version=""
release=0
run_tests=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        -version|--version|-Version)
            [ "$#" -ge 2 ] && [ -n "$2" ] && [[ "$2" != -* ]] \
                || die "$1 requires a version"
            version="$2"
            shift 2
            ;;
        -release|--release|-Release) release=1; shift ;;
        -test|--test|-Test) run_tests=1; shift ;;
        -h|--help) usage; exit 0 ;;
        *) die "unknown argument: $1 (see --help)" ;;
    esac
done

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
command -v go >/dev/null 2>&1 || die "Go is required; install the version specified in go.mod"

if [ "$run_tests" -eq 1 ]; then
    go test ./... -count=1
fi

if [ -z "$version" ]; then
    short="$(git rev-parse --short HEAD 2>/dev/null || true)"
    version="0.0.0-dev"
    if [ -n "$short" ]; then
        version+="+$short"
    fi
fi
[[ "$version" != *[[:space:]]* ]] || die "version must not contain whitespace"
ldflags="-X asb/internal/cli.versionOverride=$version"
build_flags=()
if [ "$release" -eq 1 ]; then
    build_flags+=(-trimpath)
    ldflags+=" -s -w"
fi

mkdir -p bin
go build "${build_flags[@]}" -ldflags "$ldflags" -o bin/asb ./cmd/asb
go build "${build_flags[@]}" -ldflags "$ldflags" -o bin/asb-e2e ./cmd/asb-e2e

echo "built bin/asb + bin/asb-e2e"
./bin/asb version
