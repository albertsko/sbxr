#!/usr/bin/env bash
set -euo pipefail
type=$(git cat-file -t "$GITHUB_REF")
[[ $type == tag ]]
tag_commit=$(git rev-parse "$GITHUB_REF^{commit}")
head_commit=$(git rev-parse HEAD)
[[ $tag_commit == "$head_commit" ]]
git merge-base --is-ancestor HEAD refs/remotes/origin/main
