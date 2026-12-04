#!/usr/bin/env bash
set -euo pipefail

grep_rule() {
	local rule=$1 result=0 matches match
	shift
	matches=$(git grep "$@") || result=$?
	if [[ $result -gt 1 ]]; then
		exit "$result"
	fi
	[[ -n "$matches" ]] || return 0
	while IFS= read -r match; do
		printf 'hygiene: %s: %s\n' "$rule" "$match" >&2
	done <<<"$matches"
	status=1
}

cd "$(git rev-parse --show-toplevel)"

status=0
for path in docs/decisions docs/measurements PROMPT.md mise.lock tasks/measure; do
	tracked=$(git ls-files -- "$path")
	[[ -n "$tracked" ]] || continue
	printf 'hygiene: history: %s\n' "$path" >&2
	status=1
done

grep_rule history -nE 'docs/decisions|docs/measurements|PROMPT\.md|mise\.lock|SBXR_MEASURE_' \
	-- . ':!scripts/ci/hygiene.sh'

boundary='(^|[^[:alnum:]_])'
end='([^[:alnum:]_]|$)'
stages="${boundary}stage[ _-]?[1-6]${end}|stage[1-6]|${boundary}g4[_A-Z]|${boundary}G4${end}"
stages+="|${boundary}K10${end}|phase[ -]?[ab]${end}|waiver|${boundary}ADR${end}|pre-stage|by this stage"
grep_rule stages -nIiE \
	"$stages" -- . ':!scripts/ci/hygiene.sh' ':!*.md' ':!internal/host/roots/mozilla.pem'
exit "$status"
