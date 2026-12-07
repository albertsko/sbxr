#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
status=0
for fixture in exact quoted block missing extra expression other-job internal-space multiline unrelated-job; do
	case "$fixture" in
	block) shards='\n          - vm\n          - network\n          - docker\n          - daemon' ;;
	exact) shards='[vm, network, docker, daemon]' ;;
	quoted) shards="['vm', \"network\", docker, daemon]" ;;
	other-job | unrelated-job) shards='[vm, network, docker, daemon]' ;;
	internal-space) shards='[v m, network, docker, daemon]' ;;
	multiline) shards='["vm\\nnetwork", docker, daemon]' ;;
	missing) shards='[vm, network, docker]' ;;
	extra) shards='[vm, network, docker, daemon, bogus]' ;;
	expression)
		# shellcheck disable=SC2016
		shards='${{ fromJSON(inputs.shards) }}'
		;;
	esac
	printf 'jobs:\n  e2e:\n    strategy:\n      matrix:\n        shard: %b\n' "$shards" >"$temp/workflow.yml"
	if [[ "$fixture" == other-job ]]; then
		sed 's/  e2e:/  other:/' "$temp/workflow.yml" >"$temp/other.yml"
		mv "$temp/other.yml" "$temp/workflow.yml"
	fi
	if [[ "$fixture" == unrelated-job ]]; then
		printf '  other:\n    strategy:\n      matrix:\n        shard: [bogus]\n' >>"$temp/workflow.yml"
	fi
	result=0
	bash scripts/ci/check-e2e-shards.sh "$temp/workflow.yml" >"$temp/output" 2>&1 || result=$?
	expected=1
	[[ "$fixture" != exact && "$fixture" != unrelated-job && "$fixture" != quoted && "$fixture" != block ]] || expected=0
	if [[ "$result" != "$expected" ]]; then
		printf 'check-e2e-shards-test: %s: expected %s, got %s\n' "$fixture" "$expected" "$result" >&2
		cat "$temp/output" >&2
		status=1
	fi
done
printf 'check-e2e-shards-test: status=%s\n' "$status"
exit "$status"
