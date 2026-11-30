#!/usr/bin/env bash
set -euo pipefail

arch=${1:?expected builder architecture, local tag, metadata path}
tag=${2:?expected local image tag}
metadata=${3:?expected new metadata path}
[[ $# == 3 && ! -e $metadata ]]
case "$arch" in
amd64) port=28765 ;;
arm64) port=28766 ;;
*) exit 2 ;;
esac

scripts=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
src=${KERNEL_APT_MIRROR_SOURCE:-"$scripts/../apt-mirror/main.go"}
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export BUILDX_CONFIG="${BUILDX_CONFIG:-${DOCKER_CONFIG:-$HOME/.docker}/buildx}"
export DOCKER_CONFIG="$tmp/docker"
mkdir -m 700 "$DOCKER_CONFIG"
printf '{"auths":{"unused.invalid":{}}}\n' >"$DOCKER_CONFIG/config.json"
mkdir -p "$tmp/relay/index"
cache=${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/apt-snapshot/resolute-snapshot.ubuntu.com/20261128T000000Z
[[ ! -d $cache ]] || cp -R "$cache/." "$tmp/relay/index/"
[[ ${SBXR_APT_BLOCK_SNAPSHOT_POOL:-0} != 1 ]] || touch "$tmp/relay/block-snapshot-pool"

# Shared BuildKit workers may expose the relay listener to other simultaneous builds.
# Use the reviewed relay from 0633b6516a3cf759427a32b63bc47ce3fa4f3f81, changing only its private port.
printf '%s  %s\n' f17b105fd2da469e0f2d522ae2ebdc0558ba5696c671c2c32e0046e347699c7b "$src" | sha256sum -c -
sed "s/127.0.0.1:18765/127.0.0.1:$port/" "$src" >"$tmp/main.go"
printf '%s\n' "$port" >"$tmp/relay/port"
CGO_ENABLED=0 GO111MODULE=off GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false -o "$tmp/relay/apt-mirror" "$tmp/main.go"

docker buildx build --platform "linux/$arch" --build-context "relay=$tmp/relay" \
	--provenance=false --build-arg "SOURCE_DATE_EPOCH=${KERNEL_EPOCH:?}" \
	--tag "$tag" --output type=docker,rewrite-timestamp=true,oci-mediatypes=true \
	--metadata-file "$metadata" "$scripts"
