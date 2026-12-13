#!/usr/bin/env bash
set -euo pipefail

proof=$1 commit=$2 run=$3 attempt=$4
jq -e --arg run "$run" --arg attempt "$attempt" '
	if (.id | tostring) == $run and (.run_attempt | tostring) == $attempt
	then true else error("unexpected workflow run or attempt") end
' "$proof/run.json" >/dev/null
{
	printf 'PASS: private Homebrew upgrade %s %s %s\n' "$commit" "$run" "$attempt"
	for name in sbxr-baseline sbxr; do
		grep -E "^[a-f0-9]{64}  bin/package/$name-linux-amd64\\.tar\\.gz$" "$proof/acceptance-linux-amd64-vm.txt"
	done
} | cmp - "$proof/homebrew.txt"

go run ./cmd/sbxr-suites verify-darwin upgrade "$proof/acceptance-upgrade.jsonl"
go run ./cmd/sbxr-suites verify-darwin full "$proof/acceptance-darwin-arm64-full.jsonl"
go run ./cmd/sbxr-suites verify-linux full "$proof/acceptance-linux-arm64-full.jsonl"
for suite in vm network daemon docker credentials backup; do
	go run ./cmd/sbxr-suites verify-linux "$suite" "$proof/acceptance-linux-amd64-$suite.jsonl"
done
go run ./cmd/sbxr-evidence "$proof" "$commit"
