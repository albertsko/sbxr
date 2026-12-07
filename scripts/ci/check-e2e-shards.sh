#!/usr/bin/env bash
set -euo pipefail
workflow=${1:-.github/workflows/e2e.yml}
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
awk '
/^[[:space:]]*shard:/ {
 count++
 sub(/^[[:space:]]*shard:[[:space:]]*/, "")
 sub(/[[:space:]]*#.*$/, "")
 if ($0 !~ /^\[[a-z,[:space:]-]+\][[:space:]]*$/) exit 1
 gsub(/[][]|[[:space:]]/, "")
 gsub(/,/, "\n")
 print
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
