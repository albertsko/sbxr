#!/usr/bin/env bash
set -euo pipefail
umask 022

arch=${1:?expected amd64 or arm64}
case "$arch" in
amd64)
	export ARCH=x86
	target=vmlinux
	image=/build/vmlinux
	;;
arm64)
	export ARCH=arm64
	target=Image
	image=/build/arch/arm64/boot/Image
	;;
*) exit 2 ;;
esac

[[ $# == 1 ]]
host=$(uname -m)
case "$host/$arch" in
aarch64/arm64 | x86_64/amd64) ;;
aarch64/amd64) export CROSS_COMPILE=x86_64-linux-gnu- ;;
x86_64/arm64) export CROSS_COMPILE=aarch64-linux-gnu- ;;
*) exit 1 ;;
esac
if [[ -n ${CROSS_COMPILE:-} && ${KERNEL_NATIVE_PREVIEW:-0} != 1 ]]; then
	echo 'Cross compilation is for previews only. Releases require the native target builder.' >&2
	exit 1
fi
[[ ${KERNEL_BUILDER:?} =~ (^|@)sha256:[0-9a-f]{64}$ && ${KERNEL_EPOCH:?} =~ ^[0-9]+$ ]]
: "${KERNEL_VERSION:?}" "${KERNEL_REVISION:?}" "${KERNEL_SOURCE_SHA256:?}" "${KERNEL_SEED_COMMIT:?}"
seed_sha=KERNEL_SEED_SHA256_${arch^^}
seed=/inputs/$arch.seed
printf '%s  %s\n' "${!seed_sha}" "$seed" | sha256sum -c -

export LLVM=1 LC_ALL=C TZ=UTC SOURCE_DATE_EPOCH=$KERNEL_EPOCH
KBUILD_BUILD_TIMESTAMP=$(date -u -d "@$SOURCE_DATE_EPOCH" '+%Y-%m-%d %H:%M:%S UTC')
export KBUILD_BUILD_TIMESTAMP KBUILD_BUILD_USER=sbxr KBUILD_BUILD_HOST=builder KBUILD_BUILD_VERSION=1 KCONFIG_NOTIMESTAMP=1
export KCFLAGS="-ffile-prefix-map=/src=. -ffile-prefix-map=/build=."
scripts=/work/scripts/guest-kernel
review=/out/review
mkdir -p /build "$review"
cd /build
[[ -z $(ls -A) ]] || {
	echo '/build must be empty' >&2
	exit 1
}
kmake=(make -s --no-print-directory -C /src O=/build)

cp "$seed" "$review/original.seed"
cp "$seed" .config
"${kmake[@]}" listnewconfig >"$review/listnewconfig"
"${kmake[@]}" olddefconfig
cp .config "$review/untouched.config"
sed -E '/^(# )?CONFIG_(TSI|ARM64_ACTLR_STATE|ARM64_MEMORY_MODEL_CONTROL|CAN_VIRTIO_CAN)(=| )/d' "$seed" >candidate.seed
/src/scripts/kconfig/merge_config.sh -m -O /build candidate.seed "$scripts/config/common.config" "$scripts/config/$arch.config" >"$review/merge.log"
"${kmake[@]}" olddefconfig
cp .config "$review/kernel.config"
/src/scripts/diffconfig "$seed" "$review/untouched.config" >"$review/seed-to-untouched.diff"
/src/scripts/diffconfig "$review/untouched.config" .config >"$review/untouched-to-candidate.diff"
/build-tools/sbxr-build kernel-config "$arch" .config --config-dir "$scripts/config"

"${kmake[@]}" -j"${KERNEL_JOBS:-$(nproc)}" "$target"
cmp .config "$review/kernel.config"
release=$("${kmake[@]}" kernelrelease)
[[ $release == "$KERNEL_VERSION-$KERNEL_REVISION" ]] || {
	echo "Unexpected built kernel release: $release" >&2
	exit 1
}
/build-tools/sbxr-build kernel-format "$arch" "$image"
bash "$scripts/pack.sh" "$arch" "$release" "$image"
