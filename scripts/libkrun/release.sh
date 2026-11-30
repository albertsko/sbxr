#!/usr/bin/env bash
# Publishes the libkrun artifacts that CI downloaded into dist/libkrun/libkrun-<target>/
# as a GitHub release for the annotated tag matching the upstream version and build revision,
# then downloads and verifies the published copy and prints the mise.toml pins.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh

require_env LIBKRUN_VERSION LIBKRUN_REVISION GITHUB_REF_NAME GITHUB_REPOSITORY
tag="$GITHUB_REF_NAME"
version="v$LIBKRUN_VERSION-$LIBKRUN_REVISION"
[[ "$tag" == "libkrun-$version" ]] || die "tag $tag does not match build version libkrun-$version"
if [[ "$(git cat-file -t "refs/tags/$tag")" != tag ]]; then
	printf '::error::Create libkrun release tags with git tag -a.\n'
	exit 1
fi

dir="dist/libkrun"
sums="$dir/SHA256SUMS"
rm -f "$sums"
assets=()
pins=()
for target in darwin-arm64 linux-amd64 linux-arm64; do
	name="libkrun-$version-$target.tar.gz"
	file="$dir/libkrun-$target/$name"
	[[ -f "$file" ]] || die "missing $file"

	sum="$(sha256_of "$file")"
	grep -qxF "$sum  $name" "$dir/libkrun-$target/SHA256SUMS" || die "$file does not match its SHA256SUMS"
	printf '%s  %s\n' "$sum" "$name" >>"$sums"
	assets+=("$file")
	pins+=("LIBKRUN_SHA256_$(tr '[:lower:]-' '[:upper:]_' <<<"$target") = \"$sum\"")
done

gh release create "$tag" --verify-tag --notes-from-tag --latest=false --title "$tag" "${assets[@]}" "$sums"

tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
gh release download "$tag" --dir "$tmp"
(cd -- "$tmp" && sha256sum --check --strict SHA256SUMS)
for file in "${assets[@]}"; do
	gh attestation verify "$tmp/$(basename -- "$file")" --repo "$GITHUB_REPOSITORY" \
		--signer-workflow "$GITHUB_REPOSITORY/.github/workflows/libkrun.yml" \
		--source-ref "refs/tags/$tag" --source-digest "$(git rev-parse HEAD)"
done

printf '\nPaste into the libkrun block of mise.toml:\n'
printf '%s\n' "${pins[@]}"
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
	{
		printf '### mise.toml pins for %s\n\n' "$tag"
		printf '%s\n' '~~~toml' "${pins[@]}" '~~~'
	} >>"$GITHUB_STEP_SUMMARY"
fi
