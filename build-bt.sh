#!/bin/sh
# Usage: ./build-bt.sh [--cgo] [output-directory]
set -eu
cd "$(dirname "$0")"

mode=nocgo
if [ "${1:-}" = --cgo ]; then
  mode=cgo
  shift
fi
out=${1:-}
if [ "$#" -gt 1 ] || [ "${out#-}" != "$out" ]; then
  echo "usage: $0 [--cgo] [output-directory]" >&2
  exit 2
fi

if [ "$mode" = cgo ]; then
  # The Rust static library and the Go executable must target the same host.
  if [ "$(go env GOOS GOARCH)" != "$(go env GOHOSTOS GOHOSTARCH)" ] || [ -n "${CARGO_BUILD_TARGET:-}" ]; then
    echo "Run --cgo on the target host without GOOS/GOARCH overrides or CARGO_BUILD_TARGET." >&2
    exit 2
  fi
  out=${out:-bin}
  ./build-anisette.sh
  mkdir -p "$out"
  CGO_ENABLED=1 go build -trimpath -ldflags="-s -w -X main.defaultHost=0.0.0.0" -o "$out/qqtjs" .
  echo "built $out/qqtjs (native cgo)"
else
  out=${out:-bin/linux}
  for a in amd64 arm64; do
    mkdir -p "$out/$a"
    CGO_ENABLED=0 GOOS=linux GOARCH=$a go build -trimpath -ldflags="-s -w -X main.defaultHost=0.0.0.0" -o "$out/$a/qqtjs" .
  done
fi
