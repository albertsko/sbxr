#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

# shellcheck disable=SC1091
source scripts/_lib.sh
[[ $# == 2 && ($1 == amd64 || $1 == arm64) && -n $2 ]] ||
	die 'usage: image-build.sh <amd64|arm64> <out-dir>'
: "${UBUNTU_IMAGE:?run with mise exec to set UBUNTU_IMAGE}"
: "${DOCKERFILE_SYNTAX:?run with mise exec to set DOCKERFILE_SYNTAX}"
arch=$1
out=$2
mkdir -p "$out"
ref="sbxr-docker:ci-$arch"

docker buildx build --file images/Dockerfile --platform "linux/$arch" \
	--build-arg "UBUNTU_IMAGE=$UBUNTU_IMAGE" --build-arg "BUILDKIT_SYNTAX=$DOCKERFILE_SYNTAX" \
	--tag "$ref" --sbom=true --provenance=mode=max --output "type=oci,dest=$out/image-$arch.oci.tar" .
# The containerd image store preserves the OCI index and its attestations on import and push.
docker load --input "$out/image-$arch.oci.tar"
docker run --rm --network=none --entrypoint sh "$ref" -ec \
	'test -s /usr/share/sbxr/packages.tsv && test -s /usr/share/sbxr/LICENSES.md &&
set -- /usr/share/doc/*/copyright && test -s "$1"'
