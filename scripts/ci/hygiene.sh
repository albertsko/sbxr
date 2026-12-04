#!/usr/bin/env bash
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

status=0
for path in docs/decisions docs/measurements PROMPT.md mise.lock tasks/measure; do
	tracked=$(git ls-files -- "$path")
	[[ -n "$tracked" ]] || continue
	printf 'hygiene: history: %s\n' "$path" >&2
	status=1
done

result=0
matches=$(git grep -nE 'docs/decisions|docs/measurements|PROMPT\.md|mise\.lock|SBXR_MEASURE_' \
	-- . ':!scripts/ci/hygiene.sh') || result=$?
if [[ $result -gt 1 ]]; then
	exit "$result"
fi
if [[ -n "$matches" ]]; then
	while IFS= read -r match; do
		printf 'hygiene: history: %s\n' "$match" >&2
	done <<<"$matches"
	status=1
fi

result=0
boundary='(^|[^[:alnum:]_])'
end='([^[:alnum:]_]|$)'
stages="${boundary}stage[ _-]?[1-6]${end}|stage[1-6]|${boundary}g4[_A-Z]|${boundary}G4${end}"
stages+="|${boundary}K10${end}|phase[ -]?[ab]${end}|waiver|${boundary}ADR${end}|pre-stage|by this stage"
matches=$(git grep -nIiE \
	"$stages" -- . ':!scripts/ci/hygiene.sh' ':!*.md' ':!internal/host/roots/mozilla.pem') || result=$?
if [[ $result -gt 1 ]]; then
	exit "$result"
fi
if [[ -n "$matches" ]]; then
	while IFS= read -r match; do
		printf 'hygiene: stages: %s\n' "$match" >&2
	done <<<"$matches"
	status=1
fi
exit "$status"
