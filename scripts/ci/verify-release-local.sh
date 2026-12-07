#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ $# == 1 && $1 =~ ^[1-9][0-9]*$ ]] || die 'run ID must be numeric'
[[ $(uname -s) == Darwin && $(uname -m) == arm64 ]] || die 'requires Darwin arm64'
run=$1
repo=albertsko/sbxr
temp=$(mktemp -d /tmp/sxr.XXXXXX)
trap 'rm -rf -- "$temp"' EXIT
cd -- "$scripts/../.."
gh api "repos/$repo/actions/runs/$run" >"$temp/run.json"
jq -e --argjson run "$run" '.id==$run and .repository.full_name=="albertsko/sbxr" and
	.path==".github/workflows/release.yml" and .event=="push" and
	(.run_attempt | type=="number" and .>=1) and
	(.head_branch | test("\\Av(0|[1-9][0-9]{0,8})(\\.(0|[1-9][0-9]{0,8})){2}\\z")) and
	(.head_sha | test("^[0-9a-f]{40}$"))' "$temp/run.json" >/dev/null || die 'not a release workflow run'
tag=$(jq -r .head_branch "$temp/run.json")
commit=$(jq -r .head_sha "$temp/run.json")
attempt=$(jq -r .run_attempt "$temp/run.json")
git fetch origin "refs/tags/$tag:refs/tags/$tag"
env GITHUB_REPOSITORY="$repo" GITHUB_REF="refs/tags/$tag" GITHUB_SHA="$commit" "$scripts/release-tag.sh"
for ((i = 1; i <= attempt; i++)); do
	gh api --paginate --slurp "repos/$repo/actions/runs/$run/attempts/$i/jobs" >"$temp/jobs-$i.json"
done
jq -s '[.[][] .jobs[]] | group_by(.name) | map(max_by(.run_attempt))' \
	"$temp"/jobs-*.json >"$temp/jobs.json"
jq -e '
	. as $jobs |
	["tag", "ci / lint", "ci / test", "ci / guest-tools-arm64",
	 "ci / Build (ubuntu-24.04)", "ci / Build (ubuntu-24.04-arm)", "ci / Build (macos-latest)",
	 "deps / libkrun (darwin-arm64, macos-15)", "deps / libkrun (linux-amd64, ubuntu-24.04)",
	 "deps / libkrun (linux-arm64, ubuntu-24.04-arm)", "deps / kernel (amd64, ubuntu-24.04)",
	 "deps / kernel (arm64, ubuntu-24.04-arm)", "deps / guest-tools (amd64, ubuntu-24.04)",
	 "deps / guest-tools (arm64, ubuntu-24.04-arm)", "image", "assemble",
	 "verify-linux (amd64)", "verify-linux (arm64)", "verify-darwin"] |
	all(.[]; . as $required | any($jobs[]; .name==$required)) and
	all($jobs[] | select(.name != "publish"); .status=="completed" and .conclusion=="success")
' "$temp/jobs.json" >/dev/null || die 'incomplete prerequisite job'
attempt=$(jq -r '.[] | select(.name=="assemble") | .run_attempt' "$temp/jobs.json")
[[ $attempt =~ ^[1-9][0-9]*$ ]] || die 'invalid assembly attempt'
gh run download "$run" --repo "$repo" --name "candidate-$attempt" --dir "$temp/candidate"
jq -e --arg tag "$tag" --arg commit "$commit" --arg run "$run" --arg attempt "$attempt" \
	'.tag==$tag and .commit==$commit and .run==$run and .attempt==$attempt' \
	"$temp/candidate/record.json" >/dev/null || die 'candidate identity mismatch'
"$scripts/release-check-candidate.sh" "$temp/candidate"
mkdir "$temp/release" "$temp/profile"
tar -xzf "$temp/candidate/sbxr_${tag#v}_darwin_arm64.tar.gz" -C "$temp/release"
cli=(env HOME="$temp/profile" XDG_CONFIG_HOME="$temp/config" XDG_STATE_HOME="$temp/state"
	XDG_CACHE_HOME="$temp/cache" "$temp/release/bin/sbxr")
[[ $("${cli[@]}" --version) == "sbxr version ${tag#v}" ]] || die 'release version mismatch'
[[ $(sysctl -n kern.hv_support) == 1 ]] || die 'HVF unavailable'
"${cli[@]}" doctor
"$scripts/release-smoke-vm.sh" "$temp/release"
echo 'verify-release-local: PASS'
