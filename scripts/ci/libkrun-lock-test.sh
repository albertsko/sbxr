#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source tasks/deps/libkrun/_lib.sh

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
for tool in mkdir rm sleep; do
	ln -s "$(command -v "$tool")" "$tmp/bin/$tool"
done
export PATH="$tmp/bin"
! command -v perl >/dev/null || die 'test PATH contains perl'

(
	acquire_libkrun_lock "$tmp" v1 darwin-arm64 5
	mkdir "$tmp/holder"
	printf 'ready\n' >"$tmp/first"
	for ((i = 0; i < 50; i++)); do
		[[ ! -f "$tmp/release" ]] || break
		sleep 0.1
	done
	[[ -f "$tmp/release" ]] || die 'first holder was not released'
	rm -r "$tmp/holder"
	release_libkrun_lock
) &
first=$!
for ((i = 0; i < 70; i++)); do
	[[ ! -f "$tmp/first" ]] || break
	sleep 0.1
done
[[ -f "$tmp/first" ]] || die 'first contender failed to acquire lock without perl'
(
	printf 'ready\n' >"$tmp/second-ready"
	acquire_libkrun_lock "$tmp" v1 darwin-arm64 5
	mkdir "$tmp/holder"
	printf 'acquired\n' >"$tmp/second"
	rm -r "$tmp/holder"
	release_libkrun_lock
) &
second=$!
for ((i = 0; i < 50; i++)); do
	[[ ! -f "$tmp/second-ready" ]] || break
	sleep 0.1
done
[[ -f "$tmp/second-ready" ]] || die 'second contender did not start'
sleep 1
[[ ! -f "$tmp/second" ]] || die 'second contender stole a live lock'
printf 'release\n' >"$tmp/release"
wait "$first"
wait "$second"
[[ -f "$tmp/second" && ! -d "$tmp/.v1-darwin-arm64.lock" ]] || die 'second contender failed to release lock'

sleep 30 &
dead=$!
kill "$dead"
wait "$dead" 2>/dev/null || :
mkdir "$tmp/.v1-darwin-arm64.lock"
printf '%s\n' "$dead" >"$tmp/.v1-darwin-arm64.lock/pid"
acquire_libkrun_lock "$tmp" v1 darwin-arm64 5
[[ $(<"$tmp/.v1-darwin-arm64.lock/pid") == "$$" ]] || die 'dead PID lock was not reclaimed'
release_libkrun_lock

mkdir "$tmp/.v1-darwin-arm64.lock"
printf '%s\n' "$$" >"$tmp/.v1-darwin-arm64.lock/pid"
result=0
(acquire_libkrun_lock "$tmp" v1 darwin-arm64 0) >"$tmp/output" 2>&1 || result=$?
[[ $result == 1 && $(<"$tmp/output") == *'timed out waiting for libkrun cache lock:'* ]] ||
	die 'live PID lock did not time out cleanly'
[[ $(<"$tmp/.v1-darwin-arm64.lock/pid") == "$$" ]] || die 'live PID lock was changed'
printf 'PASS libkrun lock: mutual exclusion, stale PID recovery, live PID timeout without perl\n'
