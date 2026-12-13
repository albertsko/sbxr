#!/usr/bin/env bash
set -euo pipefail

[[ $SOURCE_RUN =~ ^[1-9][0-9]*$ && $SOURCE_SHA =~ ^[0-9a-f]{40}$ && $EXPECTED_DIGEST =~ ^sha256:[0-9a-f]{64}$ ]] || {
	echo 'Expected a numeric run ID, full commit SHA and sha256 index digest.' >&2
	exit 1
}

api=repos/albertsko/sbxr/actions
run=$api/runs/$SOURCE_RUN
# Artifacts are scoped to a run, not an attempt. Never mix uploads from reruns.
check_run() {
	gh api "$run" | jq -e --arg id "$SOURCE_RUN" --arg sha "$SOURCE_SHA" '
		(.id | tostring) == $id and .run_attempt == 1 and
		.repository.full_name == "albertsko/sbxr" and .head_repository.id == .repository.id and
		.path == ".github/workflows/linux-kvm.yml" and (.event == "push" or .event == "schedule") and
		.head_branch == "main" and .head_sha == $sha and
		.status == "completed" and .conclusion == "success"
	' >/dev/null || {
		echo 'Expected a successful first-attempt Linux KVM push or schedule on main at the requested SHA.' >&2
		exit 1
	}
}

test "$GITHUB_SHA" = "$SOURCE_SHA"
test "$SOURCE_SHA" = "$(gh api repos/albertsko/sbxr/commits/main --jq .sha)"
gh api "repos/albertsko/sbxr/releases/tags/image-${EXPECTED_DIGEST#sha256:}" |
	jq -e '.immutable and (.draft | not)' >/dev/null
check_run
mkdir bin/source
cd bin/source
gh api "$run/artifacts?per_page=100" >artifacts.json
for name in image-arm64 image-amd64 docker-index; do
	record=$(jq -er --arg name "$name" --arg run "$SOURCE_RUN" --arg sha "$SOURCE_SHA" '
		[.artifacts[] | select(.name == $name)] | select(length == 1) | .[0] |
		select(.expired == false and (.workflow_run.id | tostring) == $run and
			.workflow_run.head_sha == $sha and (.digest | test("^sha256:[a-f0-9]{64}$"))) |
		[.id, .digest] | @tsv
	' artifacts.json)
	read -r id digest <<<"$record"
	gh api "$api/artifacts/$id/zip" >artifact.zip
	printf '%s  artifact.zip\n' "${digest#sha256:}" | sha256sum -c -
	mkdir "$name"
	files=(sbxr-docker.tar sbxr-docker.digest)
	if [[ $name == docker-index ]]; then
		files=(index.json digest)
	fi
	for file in "${files[@]}"; do
		unzip -p artifact.zip "$file" >"$name/$file"
	done
done
check_run
