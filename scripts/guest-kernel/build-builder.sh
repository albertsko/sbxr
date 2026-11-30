#!/usr/bin/env bash
set -euo pipefail

arch=${1:?expected builder architecture, local tag, metadata path}
tag=${2:?expected local image tag}
metadata=${3:?expected new metadata path}
[[ $# == 3 && ! -e $metadata ]]
[[ $arch == amd64 || $arch == arm64 ]]

scripts=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export BUILDX_CONFIG="${BUILDX_CONFIG:-${DOCKER_CONFIG:-$HOME/.docker}/buildx}"
export DOCKER_CONFIG="$tmp/docker"
mkdir -m 700 "$DOCKER_CONFIG"
printf '{"auths":{"unused.invalid":{}}}\n' >"$DOCKER_CONFIG/config.json"
if command -v docker-buildx >/dev/null; then
	mkdir "$DOCKER_CONFIG/cli-plugins"
	ln -s "$(command -v docker-buildx)" "$DOCKER_CONFIG/cli-plugins/docker-buildx"
fi
mkdir -p "$tmp/relay/index"
cache=${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/apt-snapshot/resolute-snapshot.ubuntu.com/20261128T000000Z
[[ ! -d $cache ]] || cp -R "$cache/." "$tmp/relay/index/"
[[ ${SBXR_APT_BLOCK_SNAPSHOT_POOL:-0} != 1 ]] || touch "$tmp/relay/block-snapshot-pool"

CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -C "$scripts/../.." -trimpath -buildvcs=false \
	-o "$tmp/relay/apt-mirror" ./scripts/apt-mirror

docker buildx build --platform "linux/$arch" --build-context "relay=$tmp/relay" \
	--provenance=false --build-arg "SOURCE_DATE_EPOCH=${KERNEL_EPOCH:?}" \
	--tag "$tag" --output type=docker,rewrite-timestamp=true,oci-mediatypes=true \
	--metadata-file "$metadata" "$scripts"
