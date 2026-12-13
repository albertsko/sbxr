#!/usr/bin/env bash
set -euo pipefail

[[ $IMAGE_RUN =~ ^[1-9][0-9]*$ && $GITHUB_REF == refs/heads/main ]]
gh api "repos/$GITHUB_REPOSITORY/actions/runs/$IMAGE_RUN" |
	jq -e --arg sha "$GITHUB_SHA" --arg repo "$GITHUB_REPOSITORY" '
		.head_sha == $sha and .head_branch == "main" and .head_repository.full_name == $repo and
		.path == ".github/workflows/linux-kvm.yml" and .conclusion == "success" and
		(.event == "push" or .event == "schedule")' >/dev/null
gh run download "$IMAGE_RUN" --name "image-$ARCH" --dir bin
gh run download "$IMAGE_RUN" --name docker-index --dir bin/original
jq -e --arg arch "$ARCH" --arg digest "$(<bin/sbxr-docker.digest)" \
	'.manifests[] | select(.platform.architecture == $arch) | .digest == $digest' bin/original/index.json >/dev/null
