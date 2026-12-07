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

permission_status=0
"$(dirname -- "${BASH_SOURCE[0]}")/workflow-permissions.sh" "$@" || permission_status=$?
awk_status=0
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
	sub(/ && matrix\.shard == \047helpers\047$/, "", value)
	sub(/ && steps\.[[:alnum:]_-]+\.outputs\.cache-hit != \047true\047$/, "", value)
	return value ~ /^github\.event_name == \047push\047 && github\.ref == \047refs\/heads\/main\047$/ ||
		value ~ /^github\.ref == \047refs\/heads\/main\047 && github\.event_name == \047push\047$/ ||
		value ~ /^github\.event_name == \047push\047 && startsWith\(github\.ref, \047refs\/tags\/\047\)$/ ||
		value ~ /^startsWith\(github\.ref, \047refs\/tags\/\047\) && github\.event_name == \047push\047$/
}
function finish() {
	if (cache && cachePath ~ /(release-root|root[.]ext4|release-image)/) fail("release-root-cache", stepLine)
	if (cache && cachePath ~ /(dist\/libkrun|candidate\/kernel)/ &&
		cacheKey !~ /(matrix[.](target|arch)|runner[.]arch)/) fail("producer-target-key", stepLine)
	if (save && !safe(condition)) fail("cache-save", stepLine)
	if (mise && !cachePolicy) fail("mise-cache-policy", stepLine)
	if (checkout && !credentials) fail("checkout-credentials", stepLine)
	save = checkout = credentials = mise = cachePolicy = 0
	cache = 0
	cachePath = cacheKey = cacheField = ""
	withIndent = -1
	condition = ""
}
FNR == 1 { finish(); runIndent = stepsIndent = stepIndent = onIndent = eventIndent = -1 }
{
	line = $0
	if (line ~ /^[[:space:]]*#/ || line ~ /^[[:space:]]*$/) next
	if (line ~ /^[[:space:]]*(-[[:space:]]+)?run:/ &&
		line ~ /\$\{\{[[:space:]]*github\.(event\.|head_ref)/) fail("untrusted-run", FNR)
	sub(/[[:space:]]+#.*$/, "", line)
	match(line, /[^ ]/)
	indent = RSTART - 1
	if (runIndent >= 0 && indent > runIndent) {
		fail("multiline-run", FNR)
	}
	runIndent = -1
	if (stepIndent >= 0 && indent < stepIndent) {
		finish()
		stepsIndent = stepIndent = -1
	}
	if (line ~ /^[[:space:]]*steps:/) {
		finish()
		stepsIndent = indent
		stepIndent = -1
	}
	if (stepsIndent >= 0 && line ~ /^[[:space:]]*-[[:space:]]/ &&
		(stepIndent < 0 || indent == stepIndent)) {
		finish()
		stepIndent = indent
		stepLine = FNR
	}
	if (onIndent >= 0 && indent <= onIndent) onIndent = eventIndent = -1
	if (line ~ /^[[:space:]]*(on|"on"|\047on\047):/) {
		onIndent = indent
		if (line ~ /(^|[^[:alnum:]_])(pull_request_target|workflow_run)([^[:alnum:]_]|$)/)
			fail("unsafe-trigger", FNR)
	}
	if (onIndent >= 0 && indent > onIndent && eventIndent < 0) eventIndent = indent
	if (onIndent >= 0 && indent == eventIndent &&
		line ~ /^[[:space:]]*(pull_request_target|workflow_run):/)
		fail("unsafe-trigger", FNR)
	if (line ~ /^[[:space:]]*(-[[:space:]]+)?if:/) condition = line
	if (line ~ /^[[:space:]]*(-[[:space:]]+)?uses:/) {
		value = line
		sub(/^.*@/, "", value)
		sub(/[[:space:]]*$/, "", value)
		if (line !~ /uses:[[:space:]]+\.\// && (length(value) != 40 || value ~ /[^[:xdigit:]]/))
			fail("action-pin", FNR)
		if (line ~ /actions\/checkout@/) checkout = 1
		if (line ~ /actions\/cache(\/save)?@/) save = 1
		if (line ~ /actions\/cache(\/(save|restore))?@/) cache = 1
		if (line ~ /jdx\/mise-action@/) mise = 1
	}
	if (withIndent >= 0 && indent <= withIndent) withIndent = -1
	if (stepIndent >= 0 &&
		((indent == stepIndent + 2 && line ~ /^[[:space:]]*with:/) ||
		(indent == stepIndent && line ~ /^[[:space:]]*-[[:space:]]+with:/))) withIndent = stepIndent + 2
	if (withIndent >= 0 && indent == withIndent + 2) {
		cacheField = ""
		if (line ~ /^[[:space:]]*path:/) { cachePath = line; cacheField = "path" }
		if (line ~ /^[[:space:]]*key:/) { cacheKey = line; cacheField = "key" }
		if (line ~ /^[[:space:]]*cache:[[:space:]]*false[[:space:]]*$/) cachePolicy = 1
		if (line ~ /^[[:space:]]*cache_save:/) cachePolicy = 1
		if (line ~ /^[[:space:]]*cache_save:/ &&
			line !~ /cache_save:[[:space:]]*false[[:space:]]*$/ && !safe(line)) fail("cache-save", FNR)
	}
	if (withIndent >= 0 && indent > withIndent + 2) {
		if (cacheField == "path") cachePath = cachePath " " line
		if (cacheField == "key") cacheKey = cacheKey " " line
	}
	if (line ~ /^[[:space:]]*persist-credentials:[[:space:]]*false[[:space:]]*$/) credentials = 1
	if (line ~ /^[[:space:]]*(-[[:space:]]+)?run:/) {
		runIndent = indent
		if (line ~ /^[[:space:]]*-/) runIndent += 2
		if (line ~ /run:[[:space:]]*[|>]/) {
			fail("multiline-run", FNR)
			runIndent = -1
		}
	}
}
END {
	finish()
	exit status
}
' "$@" || awk_status=$? # Other line-based guards back jactionlint.
if [[ $permission_status != 0 || $awk_status != 0 ]]; then
	echo 'workflow-rules: FAIL'
	exit 1
fi
echo 'workflow-rules: PASS'
