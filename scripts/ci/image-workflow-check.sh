#!/usr/bin/env bash
# shellcheck disable=SC2016 # Match literal GitHub expressions and shell commands.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
image=${1:-.github/workflows/image.yml}
e2e=${2:-.github/workflows/e2e.yml}
scripts/ci/workflow-permissions.sh "$image" "$e2e"

yq -e '
	(.on | has("workflow_call")) and
	.on.schedule[0].cron == "23 4 * * 1" and
	.jobs.push.if == "github.event_name != '\''pull_request'\''" and
	.jobs.promote.if == "github.event_name != '\''pull_request'\''" and
	.jobs.verify.if == "github.event_name != '\''pull_request'\''" and
	.jobs.push.needs == "build" and
	.jobs.verify.needs == "push" and
	(.jobs.promote.needs | sort | join(",")) == "push,verify" and
	.jobs.push.outputs.digest == "${{ steps.merge.outputs.digest }}" and
	.jobs.verify.uses == "./.github/workflows/e2e.yml" and
	.jobs.verify.with.image_ref == "ghcr.io/albertsko/sbxr-docker@${{ needs.push.outputs.digest }}" and
	.jobs.verify.with.shards == "candidate" and
	([.jobs.promote.steps[] | select(.id == "promote") | .env.INDEX_DIGEST] | join(",")) ==
		"${{ needs.push.outputs.digest }}" and
	([.jobs.promote.steps[] | select(.id == "promote") | .run] | join(",")) ==
		"digest=$(scripts/ci/image-promote.sh \"$INDEX_DIGEST\") && echo \"digest=$digest\" >>\"$GITHUB_OUTPUT\"" and
	.concurrency.group == ("default-image-${{ github.event_name == '\''pull_request'\'' && " +
		"github.ref || '\''publish'\'' }}") and
	.concurrency.cancel-in-progress == "${{ github.event_name == '\''pull_request'\'' }}"
' "$image" >/dev/null

yq -e '
	.on.workflow_call.inputs.shards.default == "all" and
	(.jobs.e2e.strategy.matrix.shard | join(",")) == "vm,network,docker,daemon" and
	.jobs.e2e.strategy.matrix.exclude ==
		("${{ fromJSON(inputs.shards == '\''candidate'\'' && " +
		"'\''[{\"shard\":\"network\"},{\"shard\":\"daemon\"}]'\'' || '\''[]'\'') }}") and
	.jobs.e2e.env.SBXR_E2E_DEFAULT_IMAGE == "${{ inputs.image_ref }}"
' "$e2e" >/dev/null
printf 'PASS image workflow contract\n'
