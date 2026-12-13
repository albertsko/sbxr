#!/usr/bin/env bash
set -euo pipefail

for suite in vm network docker daemon credentials backup; do
	record="bin/results/acceptance-linux-amd64-$suite"
	grep -E '^[0-9a-f]{64}  bin/package/sbxr-(baseline-)?linux-amd64.tar.gz$' "$record.txt" >"$record.hashes"
	test "$(wc -l <"$record.hashes")" -eq 2
	cmp bin/results/acceptance-linux-amd64-vm.hashes "$record.hashes"
done
grep -Fx 'PASS: guest credential isolation' bin/results/acceptance-linux-amd64-credentials.txt
grep -Fx 'PASS: systemd login and logout' bin/results/acceptance-linux-amd64-daemon.txt
grep -Ex 'Docker index: sha256:[0-9a-f]{64}' bin/results/acceptance-linux-amd64-docker.txt
cat bin/results/acceptance-*.jsonl >bin/results/all.jsonl
go run ./cmd/sbxr-suites verify full bin/results/all.jsonl
