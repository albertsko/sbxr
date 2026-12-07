#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
[[ $# == 2 && ($1 == amd64 || $1 == arm64) && -n $2 ]] ||
	die 'usage: image-build.sh <amd64|arm64> <out-dir>'
arch=$1
out=$2
mkdir -p "$out"
out=$(cd -- "$out" && pwd)
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
ref="sbxr-docker:ci-$arch"

tasks/image/build --arch "$arch" --tag "$ref" --out "$out/image-$arch.oci.tar" --sbom --provenance=max
# The containerd image store preserves the OCI index and its attestations on import and push.
docker load --input "$out/image-$arch.oci.tar"
docker run --rm --network=none --entrypoint sh "$ref" -ec \
	'test -s /usr/share/sbxr/packages.tsv && test -s /usr/share/sbxr/LICENSES.md &&
while IFS="$(printf "\t")" read -r package version source; do
  test -s "/usr/share/doc/${package%%:*}/copyright" || {
    echo "missing copyright notice: $package" >&2
    exit 1
  }
done </usr/share/sbxr/packages.tsv'
