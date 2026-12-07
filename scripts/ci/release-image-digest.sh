#!/usr/bin/env bash
set -euo pipefail

# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
digest=$(docker buildx imagetools inspect ghcr.io/albertsko/sbxr-docker:latest --format '{{json .Manifest}}' |
	jq -er '.digest')
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || die 'invalid default image digest'

manifest=$(docker buildx imagetools inspect "ghcr.io/albertsko/sbxr-docker@$digest" --raw)
jq -e '
	(.mediaType == "application/vnd.oci.image.index.v1+json" or
	 .mediaType == "application/vnd.docker.distribution.manifest.list.v2+json") and
	(.manifests | type == "array" and
		any(.[]; .platform.os == "linux" and .platform.architecture == "amd64") and
		any(.[]; .platform.os == "linux" and .platform.architecture == "arm64"))
' <<<"$manifest" >/dev/null || die 'default image must be an index with linux/amd64 and linux/arm64'

printf '%s\n' "$digest"
