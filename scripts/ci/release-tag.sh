#!/usr/bin/env bash
set -euo pipefail
[[ ${GITHUB_REPOSITORY:-} == albertsko/sbxr ]]
[[ ${GITHUB_REF_TYPE:-} == tag ]]
number='(0|[1-9][0-9]*)'
identifier='(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*)'
semver="^v$number\\.$number\\.$number(-$identifier(\\.$identifier)*)?(\\+[0-9A-Za-z-]+(\\.[0-9A-Za-z-]+)*)?$"
[[ ${GITHUB_REF_NAME:-} =~ $semver ]]
[[ $(git cat-file -t "refs/tags/$GITHUB_REF_NAME") == tag ]] || {
	echo 'Release requires an annotated semver tag.' >&2
	exit 1
}
[[ $(git rev-parse "refs/tags/$GITHUB_REF_NAME^{commit}") == "$GITHUB_SHA" ]]
[[ $(git rev-parse HEAD) == "$GITHUB_SHA" ]]
