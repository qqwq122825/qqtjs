#!/bin/sh
# Optional build-time choice only; default 'go build .' needs no Rust or C compiler.
set -eu
cd "$(dirname "$0")"
mkdir -p bin
rustc --edition=2021 --crate-type=lib --emit=obj -C embed-bitcode=no -C opt-level=3 -C panic=abort rust-worker/lib.rs -o bin/receptionkernel.o
ar rcs bin/libreceptionkernel.a bin/receptionkernel.o
CGO_ENABLED=1 go build -tags rustkernel -o bin/reception-rust .
echo 'built bin/reception-rust'
