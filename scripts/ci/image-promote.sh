#!/usr/bin/env bash
set -euo pipefail

# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
[[ $# == 1 && $1 =~ ^sha256:[0-9a-f]{64}$ ]] || die 'usage: image-promote.sh <sha256:index-digest>'
repo=ghcr.io/albertsko/sbxr-docker
docker buildx imagetools create -t "$repo:latest" "$repo@$1" >&2
printf '%s\n' "$1"
