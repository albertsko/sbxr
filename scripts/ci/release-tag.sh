#!/usr/bin/env bash
set -euo pipefail

# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
[[ ${GITHUB_REPOSITORY:-} == albertsko/sbxr ]] || die 'release repository must be albertsko/sbxr'
[[ ${GITHUB_REF:-} =~ ^refs/tags/v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] ||
	die 'release tag must be stable vMAJOR.MINOR.PATCH'
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ ]] || die 'invalid GITHUB_SHA'

tag=${GITHUB_REF#refs/tags/}
[[ $(git cat-file -t "refs/tags/$tag") == tag ]] || die 'release tag must be annotated'
[[ $(git rev-parse "refs/tags/$tag^{commit}") == "$GITHUB_SHA" ]] || die 'release tag does not match GITHUB_SHA'
printf '%s\n' "$tag"
