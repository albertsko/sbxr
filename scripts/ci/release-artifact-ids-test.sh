#!/usr/bin/env bash
set -euo pipefail
root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
for values in '1 2 3' 'missing 2 3' '1 missing 3' '1 2 missing' '1 1 3' 'x 2 3' '1 0 3'; do
	read -r candidate guest source <<<"$values"
	[[ $candidate != missing ]] || candidate=''
	[[ $guest != missing ]] || guest=''
	[[ $source != missing ]] || source=''
	rm -f "$tmp/downloaded"
	if CANDIDATE_ID="$candidate" GUEST_ID="$guest" SOURCE_ID="$source" \
		bash "$root/scripts/ci/release-artifact-ids.sh"; then
		touch "$tmp/downloaded"
	fi
	if [[ $values == '1 2 3' ]]; then
		[[ -f $tmp/downloaded ]] || {
			echo 'FAIL: valid immutable IDs rejected' >&2
			exit 1
		}
		continue
	fi
	[[ ! -e $tmp/downloaded ]] || {
		echo 'FAIL: invalid IDs reached download' >&2
		exit 1
	}
done
echo 'release-artifact-ids-test: PASS'
