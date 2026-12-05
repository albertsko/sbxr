#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
[[ $# == 1 && ($1 == amd64 || $1 == arm64) ]]
arch=$1
# shellcheck disable=SC1091
source scripts/_lib.sh
version="$LIBKRUN_VERSION-$LIBKRUN_REVISION"
cache_root="${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/deps/libkrun/$version"
tasks/image/build --arch "$arch"
image_dir=$(tasks/image/build --arch "$arch" --print-dir)
targets=("linux-$arch")
[[ $arch != arm64 ]] || targets+=(darwin-arm64)
for target in "${targets[@]}"; do
	tasks/deps/libkrun/download --target "$target"
	dest="bin/release-payloads/$target/libexec/sbxr"
	mkdir -p "$dest"
	lib=libkrun.so.1
	if [[ $target == darwin-arm64 ]]; then
		lib=libkrun.1.dylib
		tasks/keychain-helper "$dest/sbxr-keychain-helper"
	fi
	install -m 0755 "$cache_root/$target/$lib" "$dest/$lib"
	for file in kernel initramfs.cpio root.ext4 manifest.json kernel-NOTICE.txt; do
		install -m 0644 "$image_dir/$file" "$dest/$file"
	done
done
tar -cf "payload-$arch.tar" -C bin release-payloads
