#!/usr/bin/env bash
set -euo pipefail
workflow=${1:-.github/workflows/e2e.yml}
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
yq -e '.jobs.e2e.strategy.matrix.shard | (
	tag == "!!seq" and all_c(tag == "!!str" and test("\\A[a-z][a-z0-9_/-]*\\z")))' "$workflow" >/dev/null
yq -r '.jobs.e2e.strategy.matrix.shard[]' "$workflow" | LC_ALL=C sort >"$temp/matrix"
go list ./e2e/... >"$temp/packages"
awk '
/\/e2e\/internal(\/|$)/ { next }
{ sub(/^.*\/e2e\//, ""); print }
' "$temp/packages" | LC_ALL=C sort >"$temp/shards"
diff -u "$temp/shards" "$temp/matrix"
echo 'check-e2e-shards: PASS'
