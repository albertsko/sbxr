#!/usr/bin/env bash
set -euo pipefail
[[ $# == 2 ]] || {
	echo 'usage: release-publish.sh <candidate-dir> <tag>' >&2
	exit 2
}
candidate=$(realpath "$1")
tag=$2
sbxr-build release-check-candidate "$candidate"
jq -e --arg tag "$tag" --arg commit "$GITHUB_SHA" --arg run "$GITHUB_RUN_ID" \
	'.tag == $tag and ("v" + .version) == $tag and .commit == $commit and .run == $run
	and .signer == "linux-rcodesign"' "$candidate/record.json" >/dev/null
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
check_asset() {
	local name=$1 directory=$2 digest
	gh release download "$tag" --pattern "$name" --dir "$directory"
	digest=$(shasum -a 256 "$candidate/$name" | cut -d ' ' -f 1)
	printf '%s  %s\n' "$digest" "$directory/$name" | shasum -a 256 --check --quiet -
}

names=$(jq -er '.archives | keys[]' "$candidate/record.json")
names=$(printf '%s\nchecksums.txt\nguest-checksums.txt\nrecord.json\nsbxr.rb\n' "$names" | LC_ALL=C sort)
result=0
gh release view "$tag" --json assets,isDraft >"$tmp/release.json" 2>"$tmp/lookup-error" || result=$?
if [[ $result != 0 ]]; then
	lookup_error=$(cat "$tmp/lookup-error")
	[[ $result == 1 && $lookup_error == 'release not found' ]] || {
		cat "$tmp/lookup-error" >&2
		exit "$result"
	}
	printf '%s\n' '{"assets":[],"isDraft":false}' >"$tmp/release.json"
fi
jq -e '.isDraft == false' "$tmp/release.json" >/dev/null
existing=$(jq -er '.assets | map(.name) | sort | .[]?' "$tmp/release.json") || {
	[[ $(jq '.assets | length' "$tmp/release.json") == 0 ]]
	existing=""
}
while IFS= read -r name; do
	[[ -n "$name" ]] || continue
	grep -Fxq -- "$name" <<<"$names" || {
		echo "unexpected release asset: $name" >&2
		exit 1
	}
done <<<"$existing"
mkdir "$tmp/before" "$tmp/after"
while IFS= read -r name; do
	[[ -n "$name" ]] || continue
	check_asset "$name" "$tmp/before"
done <<<"$existing"
sbxr-guest-artifact publish-release --record "$candidate/record.json" \
	--guest-layout guest-layout --source-layout source-layout
if [[ $result != 0 ]]; then
	git for-each-ref --format='%(contents)' "refs/tags/$tag" >"$tmp/notes"
	gh release create "$tag" --verify-tag --latest --notes-file "$tmp/notes" >/dev/null
fi
while IFS= read -r name; do
	grep -Fxq -- "$name" <<<"$existing" && continue
	gh release upload "$tag" "$candidate/$name" >/dev/null
done <<<"$names"
gh release view "$tag" --json assets,isDraft >"$tmp/release.json"
jq -e '.isDraft == false' "$tmp/release.json" >/dev/null
published=$(jq -r '.assets | map(.name) | sort | .[]' "$tmp/release.json")
[[ $published == "$names" ]]
while IFS= read -r name; do
	check_asset "$name" "$tmp/after"
done <<<"$names"
if ! "$BASH" "$(dirname -- "${BASH_SOURCE[0]}")/release-publish-tap.sh" "$candidate" >"$tmp/tap.log" 2>&1; then
	cat "$tmp/tap.log" >&2
	exit 1
fi
printf 'release publication passed for %s\n' "$tag"
