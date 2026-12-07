#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ $# == 2 && ($2 == amd64 || $2 == arm64) ]] ||
	die 'usage: release-verify-linux.sh <candidate-dir> <amd64|arm64>'
candidate=$(cd -- "$1" && pwd)
arch=$2
[[ $(uname -s) == Linux ]] || die 'requires Linux'
case "$arch:$(uname -m)" in amd64:x86_64 | arm64:aarch64) ;; *) die 'host architecture mismatch' ;; esac
"$scripts/release-check-candidate.sh" "$candidate"
version=$(jq -r .version "$candidate/record.json")
temp=$(mktemp -d /tmp/sxr.XXXXXX)
trap 'rm -rf -- "$temp"' EXIT
tar -xzf "$candidate/sbxr_${version}_linux_${arch}.tar.gz" -C "$temp"
[[ $(getconf GNU_LIBC_VERSION) == "glibc $LIBKRUN_GLIBC_FLOOR" ]] || die 'runner glibc differs from floor'
"$scripts/../libkrun/check.sh" "linux-$arch" "$temp/libexec/sbxr/libkrun.so.1"
"$scripts/../libkrun/check-context.sh" "$temp/libexec/sbxr/libkrun.so.1"
cli=(env XDG_CONFIG_HOME="$temp/config" XDG_STATE_HOME="$temp/state" XDG_CACHE_HOME="$temp/cache"
	XDG_RUNTIME_DIR="$temp/run" "$temp/bin/sbxr")
[[ $("${cli[@]}" --version) == "sbxr version $version" ]] || die 'release version mismatch'
if [[ $arch == arm64 ]]; then
	echo 'release-verify-linux: PASS (arm64 load check)'
	exit
fi
[[ -r /dev/kvm && -w /dev/kvm ]] || die 'KVM is required'
"$scripts/release-smoke-vm.sh" "$temp"
echo 'release-verify-linux: PASS'
