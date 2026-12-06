#!/usr/bin/env bash
set -euo pipefail
[[ $(uname -sm) == 'Darwin arm64' ]] || {
	echo 'Requires Darwin arm64.' >&2
	exit 1
}
[[ $# == 1 && $1 =~ ^[0-9]+$ ]] || {
	echo 'usage: verify-release-local.sh <run-id>' >&2
	exit 2
}
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
gh run view "$1" --repo albertsko/sbxr \
	--json databaseId,workflowName,event,headBranch,headSha,status,conclusion,url >"$tmp/run.json"
gh api "repos/albertsko/sbxr/actions/runs/$1" >"$tmp/api.json"
jq -e --arg run "$1" --slurpfile api "$tmp/api.json" '
	.databaseId == ($run | tonumber) and
	(.status == "waiting" or (.status == "completed" and .conclusion == "success")) and
	.event == "push" and (.headBranch | startswith("v")) and
	.url == ("https://github.com/albertsko/sbxr/actions/runs/" + $run) and
	$api[0].repository.full_name == "albertsko/sbxr" and $api[0].path == ".github/workflows/release.yml" and
	$api[0].id == .databaseId and $api[0].event == .event and
	$api[0].head_branch == .headBranch and $api[0].head_sha == .headSha
' "$tmp/run.json" >/dev/null || {
	echo 'Rejecting release run identity or unsuccessful run.' >&2
	exit 1
}
tag=$(jq -er '.headBranch | @uri' "$tmp/run.json")
gh api "repos/albertsko/sbxr/git/ref/tags/$tag" >"$tmp/tag.json"
jq -e '.object.type == "tag"' "$tmp/tag.json" >/dev/null || {
	echo 'Release requires an annotated tag.' >&2
	exit 1
}
for ((depth = 0; depth < 5; depth++)); do
	type=$(jq -er '.object.type' "$tmp/tag.json")
	[[ $type == tag ]] || break
	sha=$(jq -er '.object.sha' "$tmp/tag.json")
	gh api "repos/albertsko/sbxr/git/tags/$sha" >"$tmp/tag-next.json"
	mv "$tmp/tag-next.json" "$tmp/tag.json"
done
jq -e --slurpfile run "$tmp/run.json" '
	.object.type == "commit" and .object.sha == $run[0].headSha
' "$tmp/tag.json" >/dev/null || {
	echo 'Rejecting release tag that does not resolve to the run commit within five tag objects.' >&2
	exit 1
}
gh run view "$1" --repo albertsko/sbxr --json jobs >"$tmp/jobs.json"
# Workflow needs owns the prerequisite graph, including reusable and matrix jobs.
jq -e '
	[.jobs[] | select(.name != "publish" and .name != "install")] |
	length > 0 and all(.[]; .status == "completed" and .conclusion == "success")
' "$tmp/jobs.json" >/dev/null || {
	echo 'Rejecting release run with missing or unsuccessful prerequisite jobs.' >&2
	exit 1
}
"$BASH" "$(dirname -- "${BASH_SOURCE[0]}")/release-download.sh" "$1" "$tmp"
jq -e --slurpfile run "$tmp/run.json" '
	.run == ($run[0].databaseId | tostring) and .tag == $run[0].headBranch and .commit == $run[0].headSha
' "$tmp/candidate/record.json" >/dev/null || {
	echo 'Rejecting candidate record identity.' >&2
	exit 1
}
jq -r '"Verifying tag \(.headBranch), commit \(.headSha), run \(.url)"' "$tmp/run.json"
go build -o "$tmp/sbxr-build" ./cmd/sbxr-build
go build -o "$tmp/sbxr-guest-artifact" ./cmd/sbxr-guest-artifact
"$tmp/sbxr-build" release-check-candidate "$tmp/candidate"
"$tmp/sbxr-guest-artifact" verify-release --record "$tmp/candidate/record.json" \
	--guest-layout "$tmp/guest-layout" --source-layout "$tmp/source-layout"
export QUICKSTART_GUEST_LAYOUT="$tmp/guest-layout" QUICKSTART_GUEST_TOOL="$tmp/sbxr-guest-artifact"
QUICKSTART_GUEST_DIGEST="$(jq -er .guest_digest "$tmp/candidate/record.json")"
export QUICKSTART_GUEST_DIGEST
archive=$(basename "$tmp/candidate/"*_darwin_arm64.tar.gz)
sha=$(jq -er --arg name "$archive" '.archives[$name]' "$tmp/candidate/record.json")
mise run test:quickstart prepare
mise run test:quickstart "$tmp/candidate/$archive" "$sha"
version=$(jq -er .version "$tmp/candidate/record.json")
printf 'local release verification passed for %s\n' "$version"
