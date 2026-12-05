#!/usr/bin/env bash
set -euo pipefail
umask 022
[[ $# == 2 ]] || {
	echo 'usage: build.sh {amd64|arm64} NEW_OUTPUT_DIR' >&2
	exit 2
}
arch=$1
out=$2
case "$arch" in
amd64)
	karch=x86
	target=vmlinux
	;;
arm64)
	karch=arm64
	target=Image
	;;
*)
	echo "unsupported architecture: $arch (expected amd64 or arm64)" >&2
	exit 2
	;;
esac
case "$(uname -s)/$(uname -m)/$arch" in
Linux/x86_64/amd64 | Linux/aarch64/arm64) ;;
*)
	echo "native Linux only: cannot build $arch on $(uname -s)/$(uname -m)" >&2
	exit 1
	;;
esac
[[ ! -e $out && ! -L $out ]] || {
	echo "output already exists: $out" >&2
	exit 1
}
scripts=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$scripts/../.." && pwd)
out=$(realpath -m "$out")
mkdir -p "$(dirname "$out")"
work=$(mktemp -d "$(dirname "$out")/.guest-kernel.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
bash "$scripts/stage.sh" "$work/source"
src=$work/source/src
obj=$work/obj
candidate=$work/candidate
mkdir "$obj" "$candidate"
cp "$scripts/config/$arch.defconfig" "$obj/.config"
# Prefer distro LLVM, not a runner's custom compiler cache.
kmake=(env PATH="/usr/bin:$PATH" make -s --no-print-directory -C "$src" O="$obj" ARCH="$karch" LLVM=1)
"${kmake[@]}" olddefconfig
grep -Fxq '# CONFIG_VIRTIO_FS is not set' "$obj/.config"
cd "$repo"
go run ./cmd/sbxr-build kernel-config "$arch" "$obj/.config" --config-dir "$scripts/config"
bash "$repo/e2e/testdata/kernel/check.sh" "$obj/.config"
"${kmake[@]}" -j"$(nproc)" "$target"
case "$arch" in
amd64) /usr/bin/llvm-strip --strip-debug --strip-unneeded -o "$candidate/kernel" "$obj/vmlinux" ;;
arm64) cp "$obj/arch/arm64/boot/Image" "$candidate/kernel" ;;
esac
go run ./cmd/sbxr-build kernel-format "$arch" "$candidate/kernel"
release=$("${kmake[@]}" kernelrelease)
[[ $release =~ ^[[:alnum:]._+-]+$ ]] || {
	echo 'invalid kernelrelease output' >&2
	exit 1
}
cp "$obj/.config" "$candidate/kernel.config"
printf '%s\n' "$release" >"$candidate/kernel.release"
cp "$work/source/linux.tar.xz" "$candidate/linux.tar.xz"
mv -T "$candidate" "$out"
