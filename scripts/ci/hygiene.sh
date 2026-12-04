#!/usr/bin/env bash
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

status=0
for path in docs/decisions docs/measurements PROMPT.md mise.lock tasks/measure; do
	[[ -n "$(git ls-files -- "$path")" ]] || continue
	printf 'hygiene: history: %s\n' "$path" >&2
	status=1
done

matches=$(git grep -nE 'docs/decisions|docs/measurements|PROMPT\.md|mise\.lock|SBXR_MEASURE_' \
	-- . ':!scripts/ci/hygiene.sh') || result=$?
if [[ ${result:-0} -gt 1 ]]; then
	exit "$result"
fi
if [[ -n "$matches" ]]; then
	while IFS= read -r match; do
		printf 'hygiene: history: %s\n' "$match" >&2
	done <<<"$matches"
	status=1
fi

exit "$status"
