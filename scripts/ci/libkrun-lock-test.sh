#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source tasks/deps/libkrun/_lib.sh

tmp=$(mktemp -d)
test_pid=$(exec sh -c 'printf "%s\n" "$PPID"')
cleanup() {
	local child cleanup_pid
	cleanup_pid=$(exec sh -c 'printf "%s\n" "$PPID"')
	[[ "$cleanup_pid" == "$test_pid" ]] || return 0
	while read -r child; do
		kill "$child" 2>/dev/null || :
	done < <(jobs -pr)
	wait || :
	rm -rf -- "$tmp"
}
trap cleanup EXIT

acquire_libkrun_lock "$tmp" bootstrap darwin-arm64 0
release_libkrun_lock
mkdir "$tmp/bin"
for tool in mkdir rmdir rm mv sh sleep; do
	ln -s "$(command -v "$tool")" "$tmp/bin/$tool"
done
export PATH="$tmp/bin"
! command -v perl >/dev/null || die 'test PATH contains perl'
! command -v flock >/dev/null || die 'test PATH contains flock(1)'

wait_for_file() {
	local file="$1" i
	for ((i = 0; i < 100; i++)); do
		[[ ! -f "$file" ]] || return 0
		sleep 0.1 9>&-
	done
	die "timed out waiting for $file"
}

for contender in 1 2; do
	(
		printf 'ready\n' >"$tmp/ready-$contender"
		wait_for_file "$tmp/start"
		acquire_libkrun_lock "$tmp" v1 darwin-arm64 5
		mkdir "$tmp/holder"
		printf 'held\n' >"$tmp/held-$contender"
		sleep 0.2 9>&-
		rm -r "$tmp/holder"
		release_libkrun_lock
	) &
	if [[ $contender == 1 ]]; then first=$!; else second=$!; fi
done
wait_for_file "$tmp/ready-1"
wait_for_file "$tmp/ready-2"
printf 'start\n' >"$tmp/start"
wait "$first"
wait "$second"
[[ -f "$tmp/held-1" && -f "$tmp/held-2" ]] || die 'simultaneous acquisition failed'
printf 'PASS simultaneous acquisition without perl or flock(1)\n'

(
	acquire_libkrun_lock "$tmp" killed darwin-arm64 5
	printf 'held\n' >"$tmp/kill-ready"
	while :; do sleep 0.1 9>&-; done
) &
holder=$!
wait_for_file "$tmp/kill-ready"
kill -KILL "$holder"
wait "$holder" 2>/dev/null || :
acquire_libkrun_lock "$tmp" killed darwin-arm64 1
release_libkrun_lock
printf 'PASS SIGKILL releases the kernel lock without cleanup\n'

acquire_libkrun_lock "$tmp" deadline darwin-arm64 0
began=$SECONDS
result=0
(acquire_libkrun_lock "$tmp" deadline darwin-arm64 1) >"$tmp/output" 2>&1 || result=$?
elapsed=$((SECONDS - began))
[[ $result == 1 && $(<"$tmp/output") == *'context deadline exceeded'* ]] || die 'contender did not time out'
((elapsed >= 1 && elapsed <= 3)) || die "one-second deadline took $elapsed seconds"
printf 'PASS contention honors one total deadline\n'

(release_libkrun_lock)
result=0
(acquire_libkrun_lock "$tmp" deadline darwin-arm64 0) >"$tmp/output" 2>&1 || result=$?
[[ $result == 1 && $(<"$tmp/output") == *'context deadline exceeded'* ]] || die 'subshell released its parent lock'
release_libkrun_lock
acquire_libkrun_lock "$tmp" deadline darwin-arm64 0
release_libkrun_lock
[[ -f "$tmp/.deadline-darwin-arm64.lock" ]] || die 'release removed the lock file'
printf 'PASS child descriptor close preserves the parent lock until parent release\n'
