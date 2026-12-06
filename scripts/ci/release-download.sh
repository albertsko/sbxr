#!/usr/bin/env bash
set -euo pipefail
run=$1
dest=$2
gh api --paginate --slurp "repos/albertsko/sbxr/actions/runs/$run/artifacts?per_page=100" >"$dest/artifacts.json"
attempt=$(jq -er '[.[].artifacts[] | select(.expired == false) |
	.name | capture("^candidate-(?<attempt>[0-9]+)$") | .attempt | tonumber] | max' "$dest/artifacts.json")
ids=()
for name in candidate guest-layout source-layout; do
	jq -e --arg name "$name-$attempt" --arg run "$run" '
		[.[].artifacts[] | select(.name == $name and .expired == false)] |
		if length == 1 then .[0] else error("missing or duplicate artifact") end |
		select(.workflow_run.id == ($run | tonumber)) |
		select(.digest | test("^sha256:[0-9a-f]{64}$"))
	' "$dest/artifacts.json" >"$dest/$name.json"
	id=$(jq -er .id "$dest/$name.json")
	ids+=("$id")
done
CANDIDATE_ID="${ids[0]}" GUEST_ID="${ids[1]}" SOURCE_ID="${ids[2]}" \
	"$BASH" "$(dirname -- "${BASH_SOURCE[0]}")/release-artifact-ids.sh"
for name in candidate guest-layout source-layout; do
	id=$(jq -er .id "$dest/$name.json")
	digest=$(jq -er .digest "$dest/$name.json")
	gh api "repos/albertsko/sbxr/actions/artifacts/$id/zip" >"$dest/$name.zip"
	printf '%s  %s\n' "${digest#sha256:}" "$dest/$name.zip" | shasum -a 256 --check --quiet -
	mkdir "$dest/$name"
	unzip -q "$dest/$name.zip" -d "$dest/$name"
	printf '%s id=%s digest=%s\n' "$name" "$id" "$digest"
done
jq -e --arg attempt "$attempt" '.attempt == $attempt' "$dest/candidate/record.json" >/dev/null
