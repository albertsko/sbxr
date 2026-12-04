#!/usr/bin/env bash
set -euo pipefail

if [[ $# == 0 ]]; then
	files=$(git ls-files -- '.github/workflows/*.yml' '.github/workflows/*.yaml' '.github/actions/*/action.yml')
	set --
	while IFS= read -r file; do
		[[ -n "$file" ]] || continue
		set -- "$@" "$file"
	done <<<"$files"
fi

awk '
BEGIN { status = 0 }
function fail(rule, line) {
	printf "%s:%d: workflow-rules: %s\n", FILENAME, line, rule
	status = 1
}
function safe(value) {
	sub(/^[[:space:]]*(-[[:space:]]+)?(if|cache_save):[[:space:]]*/, "", value)
	sub(/^\$\{\{[[:space:]]*/, "", value)
	sub(/[[:space:]]*\}\}[[:space:]]*$/, "", value)
	sub(/[[:space:]]*$/, "", value)
	sub(/ && steps\.go-cache\.outputs\.cache-hit != \047true\047$/, "", value)
	return value ~ /^github\.event_name == \047push\047 && github\.ref == \047refs\/heads\/main\047$/ ||
		value ~ /^github\.event_name == \047push\047 && startsWith\(github\.ref, \047refs\/tags\/\047\)$/
}
function finish() {
	if (save && !safe(condition)) fail("cache-save", stepLine)
	if (checkout && !credentials) fail("checkout-credentials", stepLine)
	save = checkout = credentials = 0
	condition = ""
}
FNR == 1 { finish(); runIndent = -1 }
{
	line = $0
	sub(/[[:space:]]+#.*$/, "", line)
	if (line ~ /^[[:space:]]*#/ || line ~ /^[[:space:]]*$/) next
	match(line, /[^ ]/)
	indent = RSTART - 1
	if (runIndent >= 0 && indent > runIndent) {
		fail("multiline-run", FNR)
	}
	runIndent = -1
	if (line ~ /^[[:space:]]*-[[:space:]]+((name|uses|if|run|id):|[&*])/) {
		finish()
		stepLine = FNR
	}
	if (line ~ /(^|[^[:alnum:]_])(pull_request_target|workflow_run)([^[:alnum:]_]|$)/)
		fail("unsafe-trigger", FNR)
	if (line ~ /^[[:space:]]*(-[[:space:]]+)?if:/) condition = line
	if (line ~ /^[[:space:]]*(-[[:space:]]+)?uses:/) {
		value = line
		sub(/^.*@/, "", value)
		sub(/[[:space:]]*$/, "", value)
		if (length(value) != 40 || value ~ /[^[:xdigit:]]/) fail("action-pin", FNR)
		if (line ~ /actions\/checkout@/) checkout = 1
		if (line ~ /actions\/cache\/save@/) save = 1
	}
	if (line ~ /^[[:space:]]*persist-credentials:[[:space:]]*false[[:space:]]*$/) credentials = 1
	if (line ~ /^[[:space:]]*cache_save:/ &&
		line !~ /cache_save:[[:space:]]*false[[:space:]]*$/ && !safe(line)) fail("cache-save", FNR)
	if (line ~ /^[[:space:]]*(-[[:space:]]+)?run:/) {
		runIndent = indent
		if (line ~ /^[[:space:]]*-/) runIndent += 2
		if (line ~ /run:[[:space:]]*[|>]/) {
			fail("multiline-run", FNR)
			runIndent = -1
		}
		if (line ~ /\$\{\{[[:space:]]*github\.(event\.|head_ref)/) fail("untrusted-run", FNR)
	}
}
END {
	finish()
	print "workflow-rules: " (status ? "FAIL" : "PASS")
	exit status
}
' "$@" # Line-based guard backing jactionlint, not a YAML parser.
