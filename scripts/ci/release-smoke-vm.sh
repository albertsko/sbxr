#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
[[ $# == 1 ]] || die 'usage: release-smoke-vm.sh <release-dir>'
release=$(cd -- "$1" && pwd)
temp=$(mktemp -d /tmp/sxr.XXXXXX)
daemon_pid=
created=false
cleanup() {
	if [[ $created == true ]]; then
		"${cli[@]}" vm stop release-smoke --force >/dev/null 2>&1 || true
		"${cli[@]}" vm rm release-smoke >/dev/null 2>&1 || true
	fi
	if [[ -n $daemon_pid ]]; then
		kill "$daemon_pid" 2>/dev/null || true
		wait "$daemon_pid" 2>/dev/null || true
	fi
	rm -rf -- "$temp"
}
trap cleanup EXIT
mkdir "$temp/profile"
cli=(env HOME="$temp/profile" XDG_CONFIG_HOME="$temp/config" XDG_STATE_HOME="$temp/state"
	XDG_CACHE_HOME="$temp/cache" XDG_RUNTIME_DIR="$temp/run" "$release/bin/sbxr")
socket=$temp/run/sbxr/daemon.sock
[[ $(uname -s) != Darwin ]] || socket=$temp/profile/.sbxr/run/daemon.sock
"${cli[@]}" __daemon >"$temp/daemon.log" 2>&1 &
daemon_pid=$!
for ((i = 0; i < 100; i++)); do
	[[ ! -S $socket ]] || break
	kill -0 "$daemon_pid" || {
		cat "$temp/daemon.log" >&2
		die 'private daemon exited'
	}
	sleep 0.1
done
[[ -S $socket ]] || die 'private daemon did not become ready'
"${cli[@]}" vm create release-smoke --image "${SBXR_E2E_ALPINE:?Run through mise}" --disk-gib 1 --memory-mib 512
created=true
config=$temp/state/sbxr/vms/release-smoke/vm.json
jq '.image.config.entrypoint=[] | .image.config.cmd=["sleep","infinity"]' "$config" >"$temp/vm.json"
cat "$temp/vm.json" >"$config"
"${cli[@]}" vm start release-smoke
[[ $("${cli[@]}" vm exec release-smoke -- printf release-smoke) == release-smoke ]] || die 'VM exec failed'
"${cli[@]}" vm stop release-smoke
"${cli[@]}" vm rm release-smoke
created=false
echo 'release-smoke-vm: PASS'
