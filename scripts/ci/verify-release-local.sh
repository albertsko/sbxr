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
daemon_pid=
cleanup() {
	if [[ -n $daemon_pid ]]; then
		"${cli[@]}" vm stop release-smoke --force >/dev/null 2>&1 || true
		kill "$daemon_pid" 2>/dev/null || true
		wait "$daemon_pid" 2>/dev/null || true
	fi
	rm -rf -- "$temp"
}
trap cleanup EXIT
gh api "repos/$repo/actions/runs/$run" >"$temp/run.json"
jq -e --argjson run "$run" '.id==$run and .repository.full_name=="albertsko/sbxr" and
	.path==".github/workflows/release.yml" and .event=="push" and
	(.run_attempt | type=="number" and .>=1) and
	(.head_branch | test("^v(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$")) and
	(.head_sha | test("^[0-9a-f]{40}$"))' "$temp/run.json" >/dev/null || die 'not a release workflow run'
tag=$(jq -r .head_branch "$temp/run.json")
commit=$(jq -r .head_sha "$temp/run.json")
attempt=$(jq -r .run_attempt "$temp/run.json")
git fetch origin "refs/tags/$tag:refs/tags/$tag"
env GITHUB_REPOSITORY="$repo" GITHUB_REF="refs/tags/$tag" GITHUB_SHA="$commit" "$scripts/release-tag.sh"
gh api --paginate --slurp "repos/$repo/actions/runs/$run/attempts/$attempt/jobs" >"$temp/jobs.json"
jq -e '
	[.[] .jobs[]] as $jobs |
	[ ["^tag$",1], ["^ci / ",6], ["^deps / ",7], ["^image$",1], ["^assemble$",1],
	  ["^verify-linux ",2], ["^verify-darwin$",1] ] |
	all(.[]; . as $required | [$jobs[] | select(.name | test($required[0]))] |
		length==$required[1] and all(.[]; .status=="completed" and .conclusion=="success"))
' "$temp/jobs.json" >/dev/null || die 'incomplete prerequisite job'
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
"${cli[@]}" __daemon >"$temp/daemon.log" 2>&1 &
daemon_pid=$!
for ((i = 0; i < 100; i++)); do
	[[ ! -S $temp/profile/.sbxr/run/daemon.sock ]] || break
	kill -0 "$daemon_pid" || {
		cat "$temp/daemon.log" >&2
		die 'private daemon exited'
	}
	sleep 0.1
done
[[ -S $temp/profile/.sbxr/run/daemon.sock ]] || die 'private daemon did not become ready'
"${cli[@]}" vm create release-smoke --image "${SBXR_E2E_ALPINE:?Run through mise}" --disk-gib 1 --memory-mib 512
config=$temp/state/sbxr/vms/release-smoke/vm.json
jq '.image.config.entrypoint=[] | .image.config.cmd=["sleep","infinity"]' "$config" >"$temp/vm.json"
cat "$temp/vm.json" >"$config"
"${cli[@]}" vm start release-smoke
[[ $("${cli[@]}" vm exec release-smoke -- printf release-smoke) == release-smoke ]] || die 'VM exec failed'
"${cli[@]}" vm stop release-smoke
"${cli[@]}" vm rm release-smoke
echo 'verify-release-local: PASS'
