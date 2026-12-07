#!/usr/bin/env bash
set -euo pipefail
digest=$(docker buildx imagetools inspect ghcr.io/albertsko/sbxr-docker:latest --format '{{json .Manifest}}' |
	jq -er '.digest')
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]
printf '%s\n' "$digest"
