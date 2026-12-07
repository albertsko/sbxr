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
mkdir "$tmp/bin"
for tool in mkdir rmdir rm mv sh sleep; do
	ln -s "$(command -v "$tool")" "$tmp/bin/$tool"
done
export PATH="$tmp/bin"
! command -v perl >/dev/null || die 'test PATH contains perl'

wait_for_file() {
	local file="$1" i
	for ((i = 0; i < 100; i++)); do
		[[ ! -f "$file" ]] || return 0
		sleep 0.1
	done
	die "timed out waiting for $file"
}

# Both contenders enter acquisition from the same gate, with no existing lock.
for contender in 1 2; do
	(
		printf 'ready\n' >"$tmp/ready-$contender"
		wait_for_file "$tmp/start"
		acquire_libkrun_lock "$tmp" v1 darwin-arm64 5
		mkdir "$tmp/holder"
		printf 'held\n' >"$tmp/held-$contender"
		sleep 0.2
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
printf 'PASS simultaneous acquisition without perl\n'

sleep 30 &
dead=$!
kill "$dead"
wait "$dead" 2>/dev/null || :
mkdir "$tmp/.v1-darwin-arm64.lock"
printf '%s\n' "$dead" >"$tmp/.v1-darwin-arm64.lock/pid"

# Pause stale-owner checks so the second reclaimer reaches the contested operation.
for contender in 1 2; do
	(
		mkdir() {
			local result=0
			command mkdir "$@" || result=$?
			if [[ $result != 0 && $1 == "$tmp/.v1-darwin-arm64.lock.guard" ]]; then
				printf 'waiting\n' >"$tmp/guard-waiting-$contender"
			fi
			return "$result"
		}
		# shellcheck disable=SC2329 # Invoked by the sourced lock acquisition.
		kill() {
			if [[ $1 == -0 && $2 == "$dead" ]]; then
				printf 'observed\n' >"$tmp/stale-$contender"
				wait_for_file "$tmp/reclaim-$contender"
				return 1
			fi
			printf 'checked\n' >"$tmp/live-checked-$contender"
			builtin kill "$@"
		}
		printf 'ready\n' >"$tmp/reclaimer-ready-$contender"
		wait_for_file "$tmp/reclaim-start"
		acquire_libkrun_lock "$tmp" v1 darwin-arm64 5
		mkdir "$tmp/holder"
		printf 'held\n' >"$tmp/reclaimed-$contender"
		wait_for_file "$tmp/release-$contender"
		[[ -f "$tmp/.v1-darwin-arm64.lock/pid" ]] || die 'reclaimer removed the live lock'
		rm -r "$tmp/holder"
		release_libkrun_lock
	) &
	if [[ $contender == 1 ]]; then first=$!; else second=$!; fi
done
wait_for_file "$tmp/reclaimer-ready-1"
wait_for_file "$tmp/reclaimer-ready-2"
printf 'start\n' >"$tmp/reclaim-start"
for ((i = 0; i < 100; i++)); do
	[[ ! -f "$tmp/stale-1" && ! -f "$tmp/stale-2" ]] || break
	sleep 0.1
done
winner=1 loser=2
if [[ ! -f "$tmp/stale-1" ]]; then winner=2 loser=1; fi
wait_for_file "$tmp/stale-$winner"
for ((i = 0; i < 100; i++)); do
	[[ ! -f "$tmp/stale-$loser" && ! -f "$tmp/guard-waiting-$loser" ]] || break
	sleep 0.1
done
[[ -f "$tmp/stale-$loser" || -f "$tmp/guard-waiting-$loser" ]] || die 'second reclaimer did not contend'
printf 'reclaim\n' >"$tmp/reclaim-$winner"
wait_for_file "$tmp/reclaimed-$winner"
printf 'reclaim\n' >"$tmp/reclaim-$loser"
wait_for_file "$tmp/live-checked-$loser"
[[ ! -f "$tmp/reclaimed-$loser" && -f "$tmp/.v1-darwin-arm64.lock/pid" ]] ||
	die 'second reclaimer stole the live lock'
printf 'release\n' >"$tmp/release-$winner"
wait_for_file "$tmp/reclaimed-$loser"
printf 'release\n' >"$tmp/release-$loser"
wait "$first"
wait "$second"
printf 'PASS two stale reclaimers preserve the live owner\n'

for state in empty missing; do
	mkdir "$tmp/.v1-darwin-arm64.lock"
	[[ "$state" != empty ]] || : >"$tmp/.v1-darwin-arm64.lock/pid"
	(
		acquire_libkrun_lock "$tmp" v1 darwin-arm64 5
		printf 'held\n' >"$tmp/$state-recovered"
		release_libkrun_lock
	) &
	waiter=$!
	sleep 1
	printf '%s\n' "$dead" >"$tmp/pid"
	mv "$tmp/pid" "$tmp/.v1-darwin-arm64.lock/pid"
	wait "$waiter"
	[[ -f "$tmp/$state-recovered" ]] || die "$state PID file aborted the waiter"
	printf 'PASS %s PID file retries\n' "$state"
done

mkdir "$tmp/.v1-darwin-arm64.lock"
printf '%s\n' "$$" >"$tmp/.v1-darwin-arm64.lock/pid"
result=0
(acquire_libkrun_lock "$tmp" v1 darwin-arm64 0) >"$tmp/output" 2>&1 || result=$?
[[ $result == 1 && $(<"$tmp/output") == *'timed out waiting for libkrun cache lock:'* ]] ||
	die 'live PID lock did not time out cleanly'
[[ $(<"$tmp/.v1-darwin-arm64.lock/pid") == "$$" ]] || die 'live PID lock was changed'
printf 'PASS live PID timeout without changing ownership\n'

rm -rf -- "$tmp/.v1-darwin-arm64.lock"
acquire_libkrun_lock "$tmp" v1 darwin-arm64 5
(release_libkrun_lock)
[[ -f "$tmp/.v1-darwin-arm64.lock/pid" ]] || die 'child released its live parent lock'
printf 'PASS child cannot release its parent lock\n'
sleep 30 &
replacement=$!
printf '%s\n' "$replacement" >"$tmp/pid"
mv "$tmp/pid" "$tmp/.v1-darwin-arm64.lock/pid"
release_libkrun_lock
[[ -f "$tmp/.v1-darwin-arm64.lock/pid" && $(<"$tmp/.v1-darwin-arm64.lock/pid") == "$replacement" ]] ||
	die 'release removed another live owner'
kill "$replacement"
wait "$replacement" 2>/dev/null || :
printf 'PASS release preserves a replacement owner\n'

mkdir "$tmp/.v1-darwin-arm64.lock.guard"
result=0
(acquire_libkrun_lock "$tmp" v1 darwin-arm64 0) >"$tmp/output" 2>&1 || result=$?
[[ $result == 1 && $(<"$tmp/output") == *'timed out waiting for libkrun lock guard:'* ]] ||
	die 'abandoned guard did not fail closed'
[[ -d "$tmp/.v1-darwin-arm64.lock.guard" ]] || die 'mutation guard was stolen'
printf 'PASS abandoned mutation guard fails closed\n'
