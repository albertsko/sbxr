#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
cp go.sum "$temp/go.sum"

printf 'libkrun fixture license\n' >"$temp/LICENSE"
bash scripts/ci/collect-notices.sh "$temp/notices" "$temp/LICENSE"
test -s "$temp/notices/github.com/docker/cli/NOTICE"
cmp "$temp/LICENSE" "$temp/notices/libkrun/LICENSE"
cmp go.sum "$temp/go.sum"

echo 'collect-notices-test: PASS'
(
	cd "$temp/notices"
	shasum -a 256 -c inventory.sha256
)
grep -Fq 'github.com/coreos/go-systemd/v22/NOTICE' "$temp/notices/inventory.sha256"

mkdir "$temp/shim"
cat >"$temp/shim/find" <<'FIND'
#!/usr/bin/env bash
set -euo pipefail
echo 'fixture traversal failure' >&2
exit 1
FIND
chmod +x "$temp/shim/find"
if PATH="$temp/shim:$PATH" bash scripts/ci/collect-notices.sh "$temp/failed" "$temp/LICENSE" \
	>"$temp/rejected" 2>&1; then
	echo 'FAIL: accepted notice traversal failure' >&2
	exit 1
fi
grep -Fq 'fixture traversal failure' "$temp/rejected"
echo 'collect-notices-inventory-test: PASS'
