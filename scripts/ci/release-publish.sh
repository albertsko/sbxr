#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ $# == 2 ]] || die 'usage: release-publish.sh <candidate-dir> <tag>'
candidate=$(cd -- "$1" && pwd)
tag=$2
[[ $("$scripts/release-tag.sh") == "$tag" ]] || die 'candidate identity mismatch'
jq -e --arg tag "$tag" --arg commit "$GITHUB_SHA" --arg run "$GITHUB_RUN_ID" \
	--arg attempt "$GITHUB_RUN_ATTEMPT" \
	'.tag==$tag and .commit==$commit and .run==$run and .attempt==$attempt' \
	"$candidate/record.json" >/dev/null || die 'candidate identity mismatch'
"$scripts/release-check-candidate.sh" "$candidate"
[[ -s $candidate/release-notes.md ]] || die 'missing release notes'
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
repo=albertsko/sbxr
cd "$candidate"
jq -r '.archives + .sources | keys[]' record.json >"$temp/names"
printf '%s\n' checksums.txt record.json sbxr.rb >>"$temp/names"
LC_ALL=C sort -o "$temp/names" "$temp/names"
assets=()
while IFS= read -r name; do assets+=("$candidate/$name"); done <"$temp/names"

gh api --paginate --slurp "repos/$repo/releases" >"$temp/releases.json"
jq --arg tag "$tag" '[.[][] | select(.tag_name==$tag)]' "$temp/releases.json" >"$temp/release.json"
[[ $(jq length "$temp/release.json") -le 1 ]] || die 'duplicate release tag'
if [[ $(jq length "$temp/release.json") == 0 ]]; then
	gh release create "$tag" --repo "$repo" --verify-tag --target "$GITHUB_SHA" --draft \
		--title "$tag" --notes-file release-notes.md
fi

mkdir "$temp/uploaded"
# Download existing bytes before any write. Never overwrite drift on a retry.
gh api --paginate --slurp "repos/$repo/releases" >"$temp/releases.json"
jq -e --arg tag "$tag" '[.[][] | select(.tag_name==$tag)] | length==1' "$temp/releases.json" >/dev/null
# A newly created draft has no assets yet.
if jq -e --arg tag "$tag" 'any(.[][]; .tag_name==$tag and (.assets | length)>0)' \
	"$temp/releases.json" >/dev/null; then
	gh release download "$tag" --repo "$repo" --dir "$temp/uploaded"
fi
# Listing the downloaded files also catches names that GitHub normalizes on upload.
for file in "$temp/uploaded/"*; do
	[[ -f $file ]] || continue
	name=${file##*/}
	grep -Fxq "$name" "$temp/names" || die "unexpected release asset: $name"
	cmp "$file" "$candidate/$name" || die "release asset drift: $name"
done
for file in "${assets[@]}"; do
	[[ ! -f $temp/uploaded/${file##*/} ]] || continue
	gh release upload "$tag" --repo "$repo" "$file"
done
rm -rf "$temp/uploaded"
mkdir "$temp/uploaded"
gh release download "$tag" --repo "$repo" --dir "$temp/uploaded"
for file in "$temp/uploaded/"*; do
	name=${file##*/}
	grep -Fxq "$name" "$temp/names" || die "unexpected release asset: $name"
done
while IFS= read -r name; do
	actual=$(shasum -a 256 "$temp/uploaded/$name" | cut -d ' ' -f1)
	expected=$(shasum -a 256 "$candidate/$name" | cut -d ' ' -f1)
	[[ $actual == "$expected" ]] || die "release asset digest mismatch: $name"
done <"$temp/names"
gh release edit "$tag" --repo "$repo" --draft=false --notes-file release-notes.md
"$scripts/release-publish-tap.sh" "$candidate"
echo 'release-publish: PASS'
