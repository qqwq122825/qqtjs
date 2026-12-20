#!/bin/sh
# Build for the local host. Leave Cargo's original archive untouched.
set -eu
cd "$(dirname "$0")"
target_dir=${CARGO_TARGET_DIR:-rust-anisette/target}
RUSTFLAGS="-C embed-bitcode=no" cargo build --release -p anisette-ffi --locked \
  --manifest-path rust-anisette/Cargo.toml --target-dir "$target_dir"
archive="$target_dir/${CARGO_BUILD_TARGET:+$CARGO_BUILD_TARGET/}release/libanisette_ffi.a"

mkdir -p bin
out=bin/libanisette_ffi.a
tmp=$(mktemp "$out.XXXXXXXX")
trap 'rm -f "$tmp"' EXIT
case $(uname -s) in
  Darwin)
    # Rust's prebuilt std can still carry bitcode. Rename only the padded
    # Mach-O segment names, keeping ar member sizes and offsets unchanged.
    LC_ALL=C perl -0777 -pe '
      s/(__(?:bitcode|cmdline)\0{7})__LLVM(?=\0{10})/${1}__LVMX/g;
      die "unhandled __LLVM segment\n" if /__LLVM\0{10}/;
    ' "$archive" > "$tmp"
    ;;
  *) cp "$archive" "$tmp" ;; # ELF objects have no Mach-O segments.
esac
test -s "$tmp"
ar -t "$tmp" >/dev/null
chmod 644 "$tmp"
if ! cmp -s "$tmp" "$out"; then
  mv -f "$tmp" "$out"
fi
echo "built $out"
