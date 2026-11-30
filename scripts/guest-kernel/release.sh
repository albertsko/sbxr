#!/usr/bin/env bash
set -euo pipefail
umask 022

repo=$(git rev-parse --show-toplevel)
KERNEL_BUILDER=$(<"$repo/scripts/guest-kernel/builder.ref")
[[ $KERNEL_BUILDER =~ ^[^[:space:]@]+@sha256:[a-f0-9]{64}$ ]]
export KERNEL_BUILDER
[[ ${KERNEL_EPOCH:?} =~ ^[0-9]+$ ]]
[[ ${KERNEL_VERSION:?} =~ ^[0-9]+(\.[0-9]+){2}$ ]]
[[ ${KERNEL_REVISION:?} =~ ^sbxr\.[1-9][0-9]*$ ]]
case ${1:-} in
amd64 | arm64) arch=$1 ;;
*) echo 'Usage: release.sh {amd64|arm64} NEW_OUTPUT_DIR' >&2 && exit 2 ;;
esac
[[ $# == 2 ]]
mkdir -- "$2"
output=$(realpath -- "$2")
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
inputs=$scratch/inputs
export DOCKER_CONFIG="$scratch/docker"
mkdir -m 700 "$DOCKER_CONFIG"
# A nonempty auth map prevents Docker from auto-selecting a platform credential store.
printf '{"auths":{"unused.invalid":{}}}\n' >"$DOCKER_CONFIG/config.json"

"$repo/scripts/guest-kernel/stage.sh" "$inputs"
image=$KERNEL_BUILDER
if [[ -n ${KERNEL_LOCAL_BUILDER:-} ]]; then
	image=$KERNEL_LOCAL_BUILDER
	actual=$(docker image inspect "$image" --format '{{.Descriptor.Digest}}')
	[[ $actual == "${KERNEL_BUILDER##*@}" ]]
else
	docker pull --platform linux/amd64 "$image"
fi
asset=sbxr-kernel-v$KERNEL_VERSION-$KERNEL_REVISION-linux-$arch.tar.gz
for pass in first second; do
	mkdir -- "$scratch/$pass"
	docker run --rm --pull=never --platform linux/amd64 --network none \
		--user "$(id -u):$(id -g)" --env HOME=/tmp \
		--env KERNEL_VERSION --env KERNEL_REVISION --env KERNEL_EPOCH --env KERNEL_BUILDER \
		--env KERNEL_SOURCE_SHA256 --env KERNEL_SEED_COMMIT \
		--env KERNEL_SEED_SHA256_AMD64 --env KERNEL_SEED_SHA256_ARM64 \
		--volume "$inputs/src:/src:ro" --volume "$inputs:/inputs:ro" \
		--volume "$repo:/work:ro" --volume "$scratch/$pass:/out" \
		--workdir /work "$image" /work/scripts/guest-kernel/build.sh "$arch"
done

# Equality of the complete compressed archives covers every member, its metadata and the gzip header.
cmp "$scratch/first/$asset" "$scratch/second/$asset"
cmp "$scratch/first/review/kernel.config" "$scratch/second/review/kernel.config"
mv -- "$scratch/first/$asset" "$scratch/first/review" "$output/"
