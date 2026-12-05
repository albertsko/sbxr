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
names=$(jq -er '.archives | keys[]' "$candidate/record.json")
names=$(printf '%s\nchecksums.txt\nrecord.json\nsbxr.rb\n' "$names" | LC_ALL=C sort)
if ! gh release view "$tag" --json assets,isDraft >"$tmp/release.json"; then
	git for-each-ref --format='%(contents)' "refs/tags/$tag" >"$tmp/notes"
	gh release create "$tag" --verify-tag --latest --notes-file "$tmp/notes"
	gh release view "$tag" --json assets,isDraft >"$tmp/release.json"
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
	gh release download "$tag" --pattern "$name" --dir "$tmp/before"
	digest=$(shasum -a 256 "$candidate/$name" | cut -d ' ' -f 1)
	printf '%s  %s\n' "$digest" "$tmp/before/$name" | shasum -a 256 --check -
done <<<"$existing"
while IFS= read -r name; do
	grep -Fxq -- "$name" <<<"$existing" && continue
	gh release upload "$tag" "$candidate/$name"
done <<<"$names"
gh release view "$tag" --json assets,isDraft >"$tmp/release.json"
jq -e '.isDraft == false' "$tmp/release.json" >/dev/null
published=$(jq -r '.assets | map(.name) | sort | .[]' "$tmp/release.json")
[[ $published == "$names" ]]
while IFS= read -r name; do
	gh release download "$tag" --pattern "$name" --dir "$tmp/after"
	digest=$(shasum -a 256 "$candidate/$name" | cut -d ' ' -f 1)
	printf '%s  %s\n' "$digest" "$tmp/after/$name" | shasum -a 256 --check -
done <<<"$names"
bash "$(dirname -- "${BASH_SOURCE[0]}")/release-publish-tap.sh" "$candidate"
