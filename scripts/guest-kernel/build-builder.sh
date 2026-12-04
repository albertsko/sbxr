#!/usr/bin/env bash
set -euo pipefail
umask 022

usage() {
	echo 'Usage: build-builder.sh build {amd64|arm64} NEW_DIR' >&2
	echo '       build-builder.sh load {amd64|arm64} ARCHIVE sha256:MANIFEST_HEX' >&2
	exit 2
}

case ${1:-} in
build) [[ $# == 3 ]] || usage ;;
load) [[ $# == 4 && $4 =~ ^sha256:[0-9a-f]{64}$ ]] || usage ;;
*) usage ;;
esac
arch=$2
[[ $arch == amd64 || $arch == arm64 ]] || usage
scripts=$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")
tag=sbxr-kernel-builder:native-$arch
export LANG=C LC_ALL=C TZ=UTC

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
go build -C "$scripts/../.." -o "$tmp/sbxr-build" ./cmd/sbxr-build
export DOCKER_HOST="${DOCKER_HOST:-unix:///var/run/docker.sock}"
[[ $DOCKER_HOST == unix://* ]] || {
	echo 'Expected a local Unix Docker socket' >&2
	exit 1
}
unset DOCKER_CONTEXT DOCKER_DEFAULT_PLATFORM
export BUILDX_CONFIG="${BUILDX_CONFIG:-${DOCKER_CONFIG:-$HOME/.docker}/buildx}"
export DOCKER_CONFIG="$tmp/docker"
mkdir -m 700 "$DOCKER_CONFIG"
printf '{"auths":{"unused.invalid":{}}}\n' >"$DOCKER_CONFIG/config.json"
if command -v docker-buildx >/dev/null; then
	mkdir "$DOCKER_CONFIG/cli-plugins"
	ln -s "$(command -v docker-buildx)" "$DOCKER_CONFIG/cli-plugins/docker-buildx"
fi
case $(docker info --format '{{.OSType}}/{{.Architecture}}') in
linux/x86_64 | linux/amd64) native=amd64 ;;
linux/aarch64 | linux/arm64) native=arm64 ;;
*) echo 'Unsupported Docker daemon platform' >&2 && exit 1 ;;
esac
[[ $native == "$arch" ]] || {
	echo "Expected a native $arch daemon, found $native" >&2
	exit 1
}

if [[ $1 == load ]]; then
	digest=$("$tmp/sbxr-build" oci-normalize "$arch" "$3")
	[[ $digest == "$4" ]] || {
		echo "Archive manifest $digest does not match $4" >&2
		exit 1
	}
	docker load --input "$3" >&2
	actual=$(docker image inspect --format '{{.Descriptor.Digest}}' "$tag")
	[[ $actual == "$4" ]] || {
		echo "Loaded descriptor $actual does not match $4" >&2
		exit 1
	}
	printf '%s\n' "$tag"
	exit 0
fi

mkdir -- "$3"
out=$(realpath -- "$3")
mkdir -p "$tmp/relay/index" "$tmp/context"
cache=${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/apt-snapshot/resolute-snapshot.ubuntu.com/20261128T000000Z
[[ ! -d $cache ]] || cp -R "$cache/." "$tmp/relay/index/"
[[ ${SBXR_APT_BLOCK_SNAPSHOT_POOL:-0} != 1 ]] || touch "$tmp/relay/block-snapshot-pool"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" GOAMD64=v1 GOARM64=v8.0 GOENV=off GOWORK=off GOFLAGS='' \
	go build -C "$scripts/../.." -mod=readonly -trimpath -buildvcs=false -o "$tmp/relay/apt-mirror" ./cmd/sbxr-apt-mirror
cp "$scripts"/{Dockerfile,install-builder.sh} "$tmp/context/"

docker buildx build --platform "linux/$arch" --no-cache --build-context "relay=$tmp/relay" \
	--provenance=false --sbom=false --build-arg SOURCE_DATE_EPOCH=0 --tag "$tag" \
	--output "type=oci,dest=$tmp/export.tar,rewrite-timestamp=true,oci-mediatypes=true,compression=gzip,compression-level=6,force-compression=true" \
	--metadata-file "$out/buildx-metadata.json" "$tmp/context"
digest=$("$tmp/sbxr-build" oci-normalize "$arch" "$tmp/export.tar" "$out/builder.oci.tar")
expected=$(jq -er '."containerimage.digest"' "$out/buildx-metadata.json")
[[ $digest == "$expected" ]] || {
	echo "Buildx reported $expected, archive contains $digest" >&2
	exit 1
}
printf '%s\n' "$digest" >"$out/manifest.digest"
printf '%s\n' "$digest"
