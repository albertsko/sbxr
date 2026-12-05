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
# Expand publish.needs from release.yml, including check.yml jobs and both payload matrix entries.
jq -e '
	.jobs as $jobs |
	["check / lint", "check / test", "check / build", "check / keychain",
	 "payload (amd64, ubuntu-24.04)", "payload (arm64, ubuntu-24.04-arm)",
	 "assemble", "verify-darwin", "verify-linux"] |
	all(.[]; . as $name |
		[$jobs[] | select(.name == $name)] |
		length == 1 and all(.[]; .conclusion == "success"))
' "$tmp/jobs.json" >/dev/null || {
	echo 'Rejecting release run with missing or unsuccessful prerequisite jobs.' >&2
	exit 1
}
gh run download "$1" --repo albertsko/sbxr --name candidate --dir "$tmp/candidate"
jq -e --slurpfile run "$tmp/run.json" '
	.run == ($run[0].databaseId | tostring) and .tag == $run[0].headBranch and .commit == $run[0].headSha
' "$tmp/candidate/record.json" >/dev/null || {
	echo 'Rejecting candidate record identity.' >&2
	exit 1
}
jq -r '"Verifying tag \(.headBranch), commit \(.headSha), run \(.url)"' "$tmp/run.json"
go build -o "$tmp/sbxr-build" ./cmd/sbxr-build
"$tmp/sbxr-build" release-check-candidate "$tmp/candidate"
archive=$(basename "$tmp/candidate/"*_darwin_arm64.tar.gz)
sha=$(jq -er --arg name "$archive" '.archives[$name]' "$tmp/candidate/record.json")
mise run test:quickstart prepare
mise run test:quickstart "$tmp/candidate/$archive" "$sha"
version=$(jq -er .version "$tmp/candidate/record.json")
printf 'local release verification passed for %s\n' "$version"
