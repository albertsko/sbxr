#!/usr/bin/env bash
set -euo pipefail
umask 022

repo=$(git rev-parse --show-toplevel)
[[ ${KERNEL_EPOCH:?} =~ ^[0-9]+$ ]]
[[ ${KERNEL_VERSION:?} =~ ^[0-9]+(\.[0-9]+){2}$ ]]
[[ ${KERNEL_REVISION:?} =~ ^sbxr\.[1-9][0-9]*$ ]]
case ${1:-} in
amd64 | arm64) arch=$1 ;;
*) echo 'Usage: release.sh {amd64|arm64} NEW_OUTPUT_DIR [builder-only]' >&2 && exit 2 ;;
esac
[[ $# == 2 || ($# == 3 && $3 == builder-only) ]]
[[ $(uname -s) == Linux && $(dpkg --print-architecture) == "$arch" ]]
mkdir -- "$2"
output=$(realpath -- "$2")
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
scripts=$repo/scripts/guest-kernel
for pass in first second; do
	"$scripts/build-builder.sh" build "$arch" "$scratch/builder-$pass"
done
first=$scratch/builder-first
second=$scratch/builder-second
cmp "$first/manifest.digest" "$second/manifest.digest"
cmp "$first/builder.oci.tar" "$second/builder.oci.tar"
digest=$(<"$first/manifest.digest")
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]
printf '%s %s\n' "$arch" "$digest" | tee "$scratch/candidate.ref"
archive=$first/builder.oci.tar
(cd "$first" && sha256sum builder.oci.tar) | tee "$first/SHA256SUMS"
if [[ ${3:-} == builder-only ]]; then
	mv -- "$first"/* "$output/"
	exit 0
fi

pin="KERNEL_BUILDER_${arch^^}"
[[ "$digest" == "${!pin:?missing builder pin}" ]]
rm -- "$second/builder.oci.tar"
export KERNEL_BUILDER="sbxr-kernel-builder@$digest"
image=$("$scripts/build-builder.sh" load "$arch" "$archive" "$digest")
export DOCKER_CONFIG="$scratch/docker"
mkdir -m 700 "$DOCKER_CONFIG"
# A nonempty auth map prevents Docker from auto-selecting a platform credential store.
printf '{"auths":{"unused.invalid":{}}}\n' >"$DOCKER_CONFIG/config.json"

inputs=$scratch/inputs
"$scripts/stage.sh" "$inputs"
asset=sbxr-kernel-v$KERNEL_VERSION-$KERNEL_REVISION-linux-$arch.tar.gz
mkdir "$scratch/bin"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -C "$repo" -o "$scratch/bin/sbxr-build" ./cmd/sbxr-build
for pass in first second; do
	mkdir -- "$scratch/$pass"
	docker run --rm --pull=never --platform "linux/$arch" --network none \
		--user "$(id -u):$(id -g)" --env HOME=/tmp \
		--env KERNEL_VERSION --env KERNEL_REVISION --env KERNEL_EPOCH --env KERNEL_BUILDER \
		--env KERNEL_SOURCE_SHA256 --env KERNEL_SEED_COMMIT \
		--env KERNEL_SEED_SHA256_AMD64 --env KERNEL_SEED_SHA256_ARM64 \
		--volume "$inputs/src:/src:ro" --volume "$inputs:/inputs:ro" \
		--volume "$repo:/work:ro" --volume "$scratch/$pass:/out" \
		--volume "$scratch/bin:/build-tools:ro" \
		--workdir /work "$image" /work/scripts/guest-kernel/build.sh "$arch"
done

# Equality of the complete compressed archives covers every member, its metadata and the gzip header.
cmp "$scratch/first/$asset" "$scratch/second/$asset"
cmp "$scratch/first/review/kernel.config" "$scratch/second/review/kernel.config"
mv -- "$scratch/first/$asset" "$scratch/first/review" "$output/"
mv -- "$archive" "$output/${asset%-linux-*}-builder-linux-$arch.oci.tar"
