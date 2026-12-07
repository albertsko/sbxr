#!/usr/bin/env bash
set -euo pipefail
workflow=${1:-.github/workflows/e2e.yml}
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
awk '
/^[[:space:]]*(#|$)/ { next }
{
	line = $0
	sub(/[[:space:]]+#.*$/, "", line)
	match(line, /[^ ]/)
	indent = RSTART - 1
	while (depth > 0 && indent <= indents[depth]) depth--
	depth++
	indents[depth] = indent
	key = line
	sub(/^[[:space:]]*/, "", key)
	sub(/:.*/, "", key)
	path[depth] = key
	if (depth != 5 || path[1] != "jobs" || path[2] != "e2e" ||
		path[3] != "strategy" || path[4] != "matrix" || key != "shard") next
	count++
	sub(/^[[:space:]]*shard:[[:space:]]*/, "", line)
	if (line !~ /^\[.*\][[:space:]]*$/) exit 1
	sub(/^\[/, "", line)
	sub(/\][[:space:]]*$/, "", line)
	n = split(line, shards, ",")
	for (i = 1; i <= n; i++) {
		sub(/^[[:space:]]*/, "", shards[i])
		sub(/[[:space:]]*$/, "", shards[i])
		if (shards[i] ~ /^".*"$/ || shards[i] ~ /^\047.*\047$/)
			shards[i] = substr(shards[i], 2, length(shards[i]) - 2)
		if (shards[i] !~ /^[a-z][a-z0-9_-]*$/) exit 1
		print shards[i]
	}
}
END { if (count != 1) exit 1 }
' "$workflow" | LC_ALL=C sort >"$temp/matrix"
go list ./e2e/... >"$temp/packages"
awk '
/\/e2e\/internal(\/|$)/ { next }
{ sub(/^.*\/e2e\//, ""); print }
' "$temp/packages" | LC_ALL=C sort >"$temp/shards"
diff -u "$temp/shards" "$temp/matrix"
echo 'check-e2e-shards: PASS'
