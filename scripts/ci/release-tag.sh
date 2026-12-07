#!/usr/bin/env bash
set -euo pipefail
[[ ${GITHUB_REPOSITORY:-} == albertsko/sbxr ]]
[[ ${GITHUB_REF:-} =~ ^refs/tags/v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ ]]
tag=${GITHUB_REF#refs/tags/}
[[ $(git cat-file -t "refs/tags/$tag") == tag ]]
[[ $(git rev-parse "refs/tags/$tag^{commit}") == "$GITHUB_SHA" ]]
printf '%s\n' "$tag"
