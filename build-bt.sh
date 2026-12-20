#!/bin/sh
set -eu
cd "$(dirname "$0")"
out=${1:-bin/linux}
mkdir -p "$out"
for a in amd64 arm64;do
 mkdir -p "$out/$a"
 CGO_ENABLED=0 GOOS=linux GOARCH=$a go build -trimpath -ldflags="-s -w -X main.defaultHost=0.0.0.0" -o "$out/$a/qqtjs" .
done
