#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
cat >"$tmp/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $* == 'release view --repo albertsko/sbxr --json tagName --jq .tagName' ]] || exit 2
printf '%s\n' "$BASELINE"
STUB
chmod +x "$tmp/gh"
export PATH="$tmp:$PATH"
status=0
for pair in v0.1.3:0.1.4 v1.2.99:1.2.100 v10.20.0:10.20.1 invalid:reject; do
	export BASELINE=${pair%:*}
	expected=${pair#*:}
	result=0
	actual=$("$BASH" scripts/ci/release-snapshot-version.sh 2>"$tmp/log") || result=$?
	if [[ $expected == reject && $result != 0 ]]; then
		continue
	fi
	if [[ $result != 0 || $actual != "$expected" ]]; then
		echo "FAIL: snapshot version for $BASELINE: expected $expected, got $actual (status $result)" >&2
		status=1
		continue
	fi
	highest=$(printf '%s\n%s\n' "${BASELINE#v}" "$actual" | sort -V | tail -1)
	[[ $highest == "$actual" && $actual != "${BASELINE#v}" ]] || status=1
done
printf 'release-snapshot-version-test: status=%s\n' "$status"
exit "$status"
