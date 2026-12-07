#!/usr/bin/env bash
set -euo pipefail

# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
[[ $# == 4 ]] || die 'usage: image-merge.sh <amd64-oci-tar> <arm64-oci-tar> <commit-sha> <date-yyyymmdd>'
[[ -f $1 && -f $2 ]] || die 'missing OCI tar file'
[[ $3 =~ ^[0-9a-f]{40}$ && $4 =~ ^[0-9]{8}$ ]] || die 'invalid commit SHA or date'
year=$((10#${4:0:4}))
month=$((10#${4:4:2}))
day=$((10#${4:6:2}))
[[ $year -gt 0 && $month -ge 1 && $month -le 12 ]] || die 'invalid date'
days=(31 28 31 30 31 30 31 31 30 31 30 31)
if ((year % 4 == 0 && (year % 100 != 0 || year % 400 == 0))); then
	days[1]=29
fi
[[ $day -ge 1 && $day -le ${days[$((month - 1))]} ]] || die 'invalid date'
repo=ghcr.io/albertsko/sbxr-docker
tag="sha-${3:0:12}"
archives=("$1" "$2")
arches=(amd64 arm64)
refs=()
metadata=$(mktemp)
trap 'rm -f "$metadata"' EXIT
for i in 0 1; do
	ref="$repo:$tag-${arches[$i]}"
	docker load --input "${archives[$i]}" >&2
	docker tag "sbxr-docker:ci-${arches[$i]}" "$ref" >&2
	result=$(docker push "$ref")
	printf '%s\n' "$result" >&2
	digest=$(sed -nE 's/^.*: digest: (sha256:[0-9a-f]{64}) size: [0-9]+$/\1/p' <<<"$result")
	[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || die 'invalid index digest'
	refs+=("$repo@$digest")
done

docker buildx imagetools create --metadata-file "$metadata" -t "$repo:$tag" -t "$repo:$4" "${refs[@]}" >&2
digest=$(yq -p=json -o=yaml -r '."containerimage.descriptor".digest' "$metadata")
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || die 'invalid index digest'
printf '%s\n' "$digest"
