#!/usr/bin/env bash
set -euo pipefail
[[ ${GITHUB_REPOSITORY:-} == albertsko/sbxr ]]
[[ ${GITHUB_REF_TYPE:-} == tag ]]
number='(0|[1-9][0-9]*)'
semver="^v$number\\.$number\\.$number$"
[[ ${GITHUB_REF_NAME:-} =~ $semver ]]
[[ $(git cat-file -t "refs/tags/$GITHUB_REF_NAME") == tag ]] || {
	echo 'Release requires an annotated stable vMAJOR.MINOR.PATCH tag.' >&2
	exit 1
}
[[ $(git rev-parse "refs/tags/$GITHUB_REF_NAME^{commit}") == "$GITHUB_SHA" ]]
[[ $(git rev-parse HEAD) == "$GITHUB_SHA" ]]
