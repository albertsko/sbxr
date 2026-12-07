#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

# shellcheck disable=SC1091
source scripts/_lib.sh
[[ -f scripts/ci/image-workflow-check.sh ]] || die 'missing image workflow contract checker'
scripts/ci/image-workflow-check.sh

# A called workflow keeps the caller's event name, including pull_request.
for event in pull_request push schedule workflow_dispatch; do
	for job in push promote; do
		condition=$(JOB=$job yq -r '.jobs[strenv(JOB)].if' .github/workflows/image.yml)
		condition=${condition/github.event_name/\'$event\'}
		result=0
		bash -c "[[ $condition ]]" || result=$?
		expected=0
		[[ $event != pull_request ]] || expected=1
		[[ $result == "$expected" ]] || die "$job has incorrect registry access for $event caller"
	done
done

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for mutation in pr-push pr-promote verify-tag promote-tag dependency permission build-permission \
	workflow-permission shards reusable publish-output concurrency schedule workflow-call; do
	case "$mutation" in
	schedule) edit='del(.on.schedule)' ;;
	workflow-call) edit='del(.on.workflow_call)' ;;
	pr-push) edit='.jobs.push.if = "always()"' ;;
	pr-promote) edit='del(.jobs.promote.if)' ;;
	verify-tag) edit='.jobs.verify.with.image_ref = "ghcr.io/albertsko/sbxr-docker:latest"' ;;
	promote-tag) edit='.jobs.promote.steps[-1].env.INDEX_DIGEST = "latest"' ;;
	dependency) edit='.jobs.promote.needs = ["push"]' ;;
	permission) edit='.jobs.verify.permissions.packages = "write"' ;;
	build-permission) edit='.jobs.build.permissions.packages = "write"' ;;
	workflow-permission) edit='.permissions.packages = "write"' ;;
	shards) edit='.jobs.verify.with.shards = "all"' ;;
	reusable) edit='.jobs.verify.uses = "./.github/workflows/ci.yml"' ;;
	publish-output) edit='.jobs.push.outputs.digest = "latest"' ;;
	concurrency) edit='.concurrency.group = "default-image"' ;;
	esac
	yq "$edit" .github/workflows/image.yml >"$tmp/image.yml"
	if scripts/ci/image-workflow-check.sh "$tmp/image.yml" >"$tmp/output" 2>&1; then
		die "workflow contract accepted $mutation"
	fi
done
for mutation in default selection forwarding; do
	case "$mutation" in
	default) edit='.on.workflow_call.inputs.shards.default = "candidate"' ;;
	selection) edit='del(.jobs.e2e.strategy.matrix.exclude)' ;;
	forwarding) edit='.jobs.e2e.env.SBXR_E2E_DEFAULT_IMAGE = "latest"' ;;
	esac
	yq "$edit" .github/workflows/e2e.yml >"$tmp/e2e.yml"
	if scripts/ci/image-workflow-check.sh .github/workflows/image.yml "$tmp/e2e.yml" >"$tmp/output" 2>&1; then
		die "e2e contract accepted $mutation"
	fi
done
printf 'PASS image workflow contracts and 17 mutations\n'
