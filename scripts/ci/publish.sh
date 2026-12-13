#!/usr/bin/env bash
set -euo pipefail

[[ $DRAFT =~ ^[1-9][0-9]*$ && $CHECKSUM =~ ^[a-f0-9]{64}$ ]]
repo="repos/$GITHUB_REPOSITORY"
release="$repo/releases/$DRAFT"
test "$GITHUB_SHA" = "$(gh api "$repo/commits/main" --jq .sha)"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
gh api "$release" >"$work/draft"
tag=$(jq -er 'select(.draft and (.prerelease | not)) | .tag_name' "$work/draft")
[[ $tag =~ ^((kernel-|libkrun-)?v[0-9]+\.[0-9]+\.[0-9]+(-sbxr\.[0-9]+)?|image-[a-f0-9]{64})$ ]]
ref=$(gh api "$repo/git/ref/tags/$tag" --jq 'select(.object.type=="tag") | .object.sha')
[[ $ref =~ ^[a-f0-9]{40}$ ]]
gh api "$repo/git/tags/$ref" | jq -e --arg sha "$GITHUB_SHA" --arg tag "$tag" \
	'.tag == $tag and .object.type == "commit" and .object.sha == $sha' >/dev/null

# Compare GitHub's upload digests to the independently approved file list.
asset() {
	local id
	id=$(jq -er --arg name "$1" '.assets[] | select(.name == $name) | .id' "$work/draft")
	gh api "$repo/releases/assets/$id" -H 'Accept: application/octet-stream'
}
asset SHA256SUMS >"$work/sums"
asset acceptance.json >"$work/acceptance.json"
(
	cd "$work"
	printf '%s  sums\n' "$CHECKSUM" | sha256sum -c -
	grep -E '^[0-9a-f]{64}  \./acceptance\.json$' sums | sha256sum -c -
	jq -e 'all(.assets[]; .state == "uploaded" and (.name | test("^[A-Za-z0-9._+-]+$")))' draft >/dev/null
	jq -er '.assets[] | select(.name != "SHA256SUMS") |
		(.digest | ltrimstr("sha256:")) + "  ./" + .name' draft | LC_ALL=C sort >uploaded
	LC_ALL=C sort sums | cmp - uploaded
)
run=$(jq -er --arg tag "$tag" --arg sha "$GITHUB_SHA" 'select(.tag == $tag and .commit == $sha) | .run' "$work/acceptance.json")
[[ $run =~ ^[0-9]+$ ]]
latest=false
event=push
if [[ $tag == v* ]]; then
	latest=true
	event=workflow_dispatch
fi
gh api "$repo/actions/runs/$run" | jq -e --arg sha "$GITHUB_SHA" --arg repo "$GITHUB_REPOSITORY" \
	--arg event "$event" --arg tag "$tag" --arg attempt "$(jq -er .attempt "$work/acceptance.json")" '
	.head_sha == $sha and .head_branch == "main" and .head_repository.full_name == $repo and
	.path == ".github/workflows/linux-kvm.yml" and .conclusion == "success" and
	((($tag | startswith("image-")) | not) or .run_attempt == 1) and
	(.run_attempt | tostring) == $attempt and
	(.event == $event or (($tag | startswith("image-")) and .event == "schedule"))' >/dev/null
gh api "$release" --method PATCH -F draft=false -f make_latest="$latest" |
	jq -er 'select(.immutable and (.draft | not)) | .html_url'
