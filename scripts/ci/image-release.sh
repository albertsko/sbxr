#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

case "${1:-}" in
build)
	arch="${2:?architecture required}"
	work="${3:?work directory required}/image-release"
	mkdir -p "$work/kernels/linux-$arch"
	# The merger verifies the complete image inventory, including root.ext4.
	mise run image:build --arch "$arch" --release --kernel-dir "$PWD/candidate" --out "$work/images"
	# Kernel debug objects and build logs are not merge inputs.
	cp candidate/{kernel,kernel.config,kernel.release,linux.tar.xz} "$work/kernels/linux-$arch/"
	tar -C "$work" -Sczf "$3/image-release-$arch.tar.gz" images kernels
	;;
merge)
	work="${2:?work directory required}/image-release"
	mkdir -p "$work"
	for arch in amd64 arm64; do
		tar -C "$work" -xzf "$2/image-release-$arch.tar.gz"
	done
	# Invoke the offline task directly, without tool installation or dependency setup.
	bash tasks/image/sources "$work/images" "$work/kernels" "$work/sources"
	(cd "$work/sources" && sha256sum --check SHA256SUMS)
	printf 'Merged release source size (bytes): '
	du --summarize --bytes "$work/sources"
	printf 'Merged release source size (human-readable): '
	du --summarize --human-readable "$work/sources"
	;;
*)
	printf 'usage: %s build ARCH WORK_DIR | merge WORK_DIR\n' "$0" >&2
	exit 1
	;;
esac
