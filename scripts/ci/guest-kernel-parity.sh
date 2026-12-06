#!/usr/bin/env bash
set -euo pipefail
# Check the maintained choices with Ubuntu 26.04's LLVM 21.
if [[ ${1:-} != --inside ]]; then
	exec docker run --rm -v "$PWD:/repo:ro" -w /repo -e GUEST_LINUX_VERSION -e GUEST_LINUX_SHA256 "${LIBKRUN_BUILD_IMAGE:?Run through mise}" \
		bash scripts/ci/guest-kernel-parity.sh --inside
fi
[[ $(uname -m) == x86_64 ]]
apt-get -o APT::Update::Error-Mode=any update
apt-get install -y --no-install-recommends build-essential clang lld llvm bc bison flex \
	libelf-dev libssl-dev pkg-config xz-utils
/usr/bin/clang --version | grep -Fx 'Ubuntu clang version 21.1.8 (6ubuntu1)'
/usr/bin/ld.lld --version | grep -F '21.1.8'
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
# shellcheck source=scripts/guest-kernel/source-pin.sh
# shellcheck disable=SC1091
source scripts/guest-kernel/source-pin.sh
printf '%s  %s\n' "$GUEST_LINUX_SHA256" candidate/linux.tar.xz | sha256sum -c -
mkdir "$work/src" "$work/obj"
tar -xJf candidate/linux.tar.xz -C "$work/src" --strip-components=1
cp scripts/guest-kernel/config/amd64.defconfig "$work/obj/.config"
PATH="/usr/bin:$PATH" make -s --no-print-directory -C "$work/src" O="$work/obj" ARCH=x86 LLVM=1 \
	olddefconfig savedefconfig
grep -E '^# CONFIG_[A-Za-z0-9_]+ is not set$|^[^#[:space:]]' "$work/obj/defconfig" >"$work/choices"
grep -vxFf scripts/guest-kernel/config/amd64.defconfig "$work/choices" >"$work/missing" || [[ $? == 1 ]]
cat "$work/missing"
test ! -s "$work/missing"
echo 'Native amd64 defconfig completeness: PASS'
