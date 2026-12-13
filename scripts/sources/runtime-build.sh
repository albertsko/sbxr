#!/usr/bin/env bash
# Run with bash on the native target with the pinned Rust toolchain and a C compiler.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
version=$(cat sbxr-rust-version)
if [[ $(rustc --version) != "rustc $version "* ]]; then
	echo "Install Rust $version before building offline." >&2
	exit 1
fi

export CARGO_TARGET_DIR="$PWD/target"
if [[ $(uname -s) == Darwin ]]; then
	export MACOSX_DEPLOYMENT_TARGET=14.0
fi
cargo build --frozen --release -p libkrun --no-default-features --features blk,net

out=$CARGO_TARGET_DIR/release
if [[ $(uname -s) == Darwin ]]; then
	install_name_tool -id @loader_path/libkrun.dylib "$out/libkrun.dylib"
	codesign --force --sign - "$out/libkrun.dylib"
	codesign --verify --strict "$out/libkrun.dylib"
	cc -Iinclude sbxr-check.c "$out/libkrun.dylib" -o "$out/check"
else
	ln -sf libkrun.so "$out/libkrun.so.1"
	cc -Iinclude sbxr-check.c "$out/libkrun.so" -Wl,-rpath,"\$ORIGIN" -o "$out/check"
fi
"$out/check"
