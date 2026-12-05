#!/usr/bin/env bash
set -euo pipefail
# The captured config records Ubuntu 26.04's LLVM 21, not the runner's LLVM.
if [[ ${1:-} != --inside ]]; then
	exec docker run --rm -v "$PWD:/repo:ro" -w /repo ubuntu:26.04 \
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
cp scripts/guest-kernel/config/amd64.full.config "$work/obj/.config"
PATH="/usr/bin:$PATH" make -s --no-print-directory -C "$work/src" O="$work/obj" ARCH=x86 LLVM=1 olddefconfig
"$work/src/scripts/diffconfig" scripts/guest-kernel/config/amd64.full.config "$work/obj/.config" >"$work/config.diff"
cat "$work/config.diff"
test ! -s "$work/config.diff"
echo 'Captured amd64 Kconfig equivalence: PASS (zero symbol/value changes)'
