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
daemon_pid=
cleanup() {
	if [[ -n $daemon_pid ]]; then
		"${cli[@]}" vm stop release-smoke --force >/dev/null 2>&1 || true
		kill "$daemon_pid" 2>/dev/null || true
		wait "$daemon_pid" 2>/dev/null || true
	fi
	rm -rf -- "$temp"
}
trap cleanup EXIT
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
"${cli[@]}" __daemon >"$temp/daemon.log" 2>&1 &
daemon_pid=$!
for ((i = 0; i < 100; i++)); do
	[[ ! -S $temp/run/sbxr/daemon.sock ]] || break
	kill -0 "$daemon_pid" || {
		cat "$temp/daemon.log" >&2
		die 'private daemon exited'
	}
	sleep 0.1
done
[[ -S $temp/run/sbxr/daemon.sock ]] || die 'private daemon did not become ready'
"${cli[@]}" vm create release-smoke --image "${SBXR_E2E_ALPINE:?Run through mise}" --disk-gib 1 --memory-mib 512
config=$temp/state/sbxr/vms/release-smoke/vm.json
jq '.image.config.entrypoint=[] | .image.config.cmd=["sleep","infinity"]' "$config" >"$temp/vm.json"
cat "$temp/vm.json" >"$config"
"${cli[@]}" vm start release-smoke
[[ $("${cli[@]}" vm exec release-smoke -- printf release-smoke) == release-smoke ]] || die 'VM exec failed'
"${cli[@]}" vm stop release-smoke
"${cli[@]}" vm rm release-smoke
echo 'release-verify-linux: PASS'
