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
tracked=$(git ls-files ':(glob)scripts/**')
while IFS= read -r path; do
	[[ -n "$path" ]] || continue
	case "$path" in
	*.sh | scripts/libkrun/bundle.mk | scripts/guest-kernel/Dockerfile | scripts/guest-kernel/stable.gpg) continue ;;
	esac
	directory=${path%/*}
	name=${path##*/}
	case "$directory" in
	scripts/libkrun/canary | scripts/guest-kernel/config) continue ;;
	scripts/libkrun) [[ $name != *.txt ]] || continue ;;
	scripts/guest-kernel) [[ $name != *.md ]] || continue ;;
	esac
	printf 'hygiene: scripts-bash-only: %s\n' "$path" >&2
	status=1
done <<<"$tracked"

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
python_exclusions=(
	':!scripts/ci/hygiene.sh'
	':!packaging/promote.py'                    # Task 12 removes this exclusion.
	':!packaging/check-receipts.py'             # Task 12 removes this exclusion.
	':!.github/workflows/release.yml'           # Task 12 removes this exclusion.
	':!.github/workflows/release-artifacts.yml' # Task 12 removes this exclusion.
)
tracked=$(git ls-files -- '*.py' "${python_exclusions[@]}")
if [[ -n "$tracked" ]]; then
	printf 'hygiene: python: %s\n' "$tracked" >&2
	status=1
fi
python_pattern="python3|${boundary}uv (run|pip)|pipx|wheels\\.lock|\\.py${end}"
grep_rule python -nE "$python_pattern" -- . "${python_exclusions[@]}" \
	':!images/Dockerfile' ':!scripts/guest-kernel/install-builder.sh'
result=0
docker_matches=$(git grep -nE "$python_pattern" -- \
	images/Dockerfile scripts/guest-kernel/install-builder.sh) || result=$?
[[ $result -le 1 ]] || exit "$result"
package_exclusion="^[[:space:]]*\\| grep -vE '\\^\\(python3\\)\\$' \\\\$"
while IFS= read -r match; do
	[[ -n "$match" ]] || continue
	line=${match#*:}
	line=${line#*:}
	if [[ $match == images/Dockerfile:* ]]; then
		[[ $line =~ $package_exclusion ]] && continue
		bytecode_source="    source=\${directory%/*}/\${name%%.*}.py"
		[[ $line == "$bytecode_source" ]] && continue # Guest package cleanup is not Python code.
	fi
	if [[ $match == scripts/guest-kernel/install-builder.sh:* ]]; then
		pinned_packages=$'\tpython3=3.14.3-0ubuntu2 xz-utils=5.8.3-1ubuntu0.1 zstd=1.5.7+dfsg-3'
		[[ $line == "$pinned_packages" ]] && continue # The pinned kernel builder contents must not change.
	fi
	printf 'hygiene: python: %s\n' "$match" >&2
	status=1
done <<<"$docker_matches"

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
