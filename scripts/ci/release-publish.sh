#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ $# == 2 ]] || die 'usage: release-publish.sh <candidate-dir> <tag>'
candidate=$(cd -- "$1" && pwd)
tag=$2
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
umask 077
if [[ -n ${TAP_DEPLOY_KEY:-} ]]; then
	printf '%s\n' "$TAP_DEPLOY_KEY" >"$temp/key"
	export TAP_DEPLOY_KEY_FILE=$temp/key
fi
unset TAP_DEPLOY_KEY
cd -- "$scripts/../.."
[[ $("$scripts/release-tag.sh") == "$tag" ]] || die 'candidate identity mismatch'
[[ ${SBXR_RELEASE_ATTEMPT:-} =~ ^[1-9][0-9]*$ ]] || die 'invalid assembly attempt'
jq -e --arg tag "$tag" --arg commit "$GITHUB_SHA" --arg run "$GITHUB_RUN_ID" \
	--arg attempt "$SBXR_RELEASE_ATTEMPT" \
	'.tag==$tag and .commit==$commit and .run==$run and .attempt==$attempt' \
	"$candidate/record.json" >/dev/null || die 'candidate identity mismatch'
"$scripts/release-check-candidate.sh" "$candidate"
digest=$(jq -r .default_image_digest "$candidate/record.json")
printf 'Default image: ghcr.io/albertsko/sbxr-docker:latest@%s\n' "$digest" >"$temp/notes"
cmp -s "$temp/notes" "$candidate/release-notes.md" || die 'release notes image digest mismatch'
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
if jq -e 'any(.[]; (.assets | length)>0)' "$temp/release.json" >/dev/null; then
	gh release download "$tag" --repo "$repo" --dir "$temp/uploaded"
fi
for file in "$temp/uploaded/"*; do
	[[ -f $file ]] || continue
	name=${file##*/}
	grep -Fxq "$name" "$temp/names" || die "unexpected release asset: $name"
	cmp "$file" "$candidate/$name" || die "release asset drift: $name"
done
uploaded=false
for file in "${assets[@]}"; do
	[[ ! -f $temp/uploaded/${file##*/} ]] || continue
	gh release upload "$tag" --repo "$repo" "$file"
	uploaded=true
done
if [[ $uploaded == true ]]; then
	rm -rf "$temp/uploaded"
	mkdir "$temp/uploaded"
	gh release download "$tag" --repo "$repo" --dir "$temp/uploaded"
fi
for file in "$temp/uploaded/"*; do
	name=${file##*/}
	grep -Fxq "$name" "$temp/names" || die "unexpected release asset: $name"
done
while IFS= read -r name; do
	actual=$(shasum -a 256 "$temp/uploaded/$name" | cut -d ' ' -f1)
	expected=$(shasum -a 256 "$candidate/$name" | cut -d ' ' -f1)
	[[ $actual == "$expected" ]] || die "release asset digest mismatch: $name"
done <"$temp/names"
"$scripts/release-publish-tap.sh" "$candidate" "$temp/tap"
gh release edit "$tag" --repo "$repo" --draft=false --notes-file release-notes.md
# A concurrent tap change rejects this push rather than replacing another publisher's work.
git -C "$temp/tap/checkout" push origin HEAD
echo 'release-publish: PASS'
