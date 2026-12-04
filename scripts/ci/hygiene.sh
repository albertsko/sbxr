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
	"$stages" -- . ':!scripts/ci/hygiene.sh' ':!internal/host/roots/mozilla.pem'

# Out of scope: multiline links, filename parentheses, nested 4-backtick fences and unequal inline delimiter runs.
inline_link='\]\([[:space:]]*(<[^>]+>|[^[:space:]()]+)'
reference_link='^[[:space:]]*\[[^]]+\]:[[:space:]]*(<[^>]+>|[^[:space:]]+)'
code_fence='^[[:space:]]*(`{3,}|~{3,})'
inline_code="\`+[^\`]*\`+"
markdown_files=$(mktemp)
trap 'rm -f "$markdown_files"' EXIT
git ls-files -z -- '*.md' >"$markdown_files"
while IFS= read -r -d '' file; do
	directory=$(dirname -- "$file")
	line_number=0
	fence=
	while IFS= read -r line || [[ -n "$line" ]]; do
		line_number=$((line_number + 1))
		if [[ -n "$fence" ]]; then
			[[ $line =~ $closing_fence ]] && fence=
			continue
		fi
		if [[ $line =~ $code_fence ]]; then
			fence=${BASH_REMATCH[1]}
			fence_length=${#fence}
			closing_fence="^[[:space:]]*${fence:0:1}{${fence_length},}[[:space:]]*$"
			continue
		fi
		while [[ $line =~ $inline_code ]]; do
			line=${line/"${BASH_REMATCH[0]}"/}
		done
		targets=()
		if [[ $line =~ $reference_link ]]; then
			targets+=("${BASH_REMATCH[1]}")
		fi
		while [[ $line =~ $inline_link ]]; do
			targets+=("${BASH_REMATCH[1]}")
			line=${line#*"${BASH_REMATCH[0]}"}
		done
		[[ ${#targets[@]} -gt 0 ]] || continue
		for target in "${targets[@]}"; do
			target=${target#<}
			target=${target%>}
			[[ $target =~ ^[[:alpha:]][[:alnum:]+.-]*: || $target == /* ]] && continue
			target=${target%%[?#]*}
			[[ -n "$target" ]] || continue
			[[ -e "$directory/$target" ]] && continue
			printf 'hygiene: links: %s:%s: %s\n' "$file" "$line_number" "$target" >&2
			status=1
		done
	done <"$file"
done <"$markdown_files"
exit "$status"
