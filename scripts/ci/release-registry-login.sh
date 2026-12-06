#!/usr/bin/env bash
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${GITHUB_REPOSITORY:-} == albertsko/sbxr ]]
directory=$(mktemp -d)
chmod 700 "$directory"
jq -n --arg token "$(printf '%s:%s' "$GITHUB_ACTOR" "$GH_TOKEN" | base64 | tr -d '\n')" \
	'{auths:{"ghcr.io":{auth:$token}}}' >"$directory/config.json"
printf 'DOCKER_CONFIG=%s\n' "$directory" >>"$GITHUB_ENV"
