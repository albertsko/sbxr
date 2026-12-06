#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

[[ "$(uname -s)" == Linux ]]
args=("--skip=publish,announce")
tag=""
if [[ "$GITHUB_REF_TYPE" == tag ]]; then
	tag="$GITHUB_REF_NAME"
	[[ "$(git cat-file -t "refs/tags/$tag")" == tag ]] || {
		echo 'Create release tags with git tag -a.' >&2
		exit 1
	}
	tag_commit=$(git rev-parse "refs/tags/$tag^{commit}")
	head_commit=$(git rev-parse HEAD)
	[[ $tag_commit == "$head_commit" ]]
else
	[[ "$GITHUB_EVENT_NAME" == workflow_dispatch ]]
	export SBXR_SNAPSHOT_VERSION
	SBXR_SNAPSHOT_VERSION=$(scripts/ci/release-snapshot-version.sh)
	args+=(--snapshot)
fi
mkdir candidate
mkdir -p bin
mkdir -p payloads/kernels
for arch in amd64 arm64; do
	tar -xf "payloads/image-$arch.tar" -C payloads
	mv "payloads/kernel-$arch" "payloads/kernels/linux-$arch"
done
guest_version=${tag:-v$SBXR_SNAPSHOT_VERSION}
guest_digest=$(go run ./cmd/sbxr-guest-artifact pack --version "$guest_version" --images payloads --out guest-layout)
mise run image:sources "$PWD/payloads" "$PWD/payloads/kernels" "$PWD/merged-sources"
for arch in amd64 arm64; do
	cmp "merged-sources/packages/$arch.tsv" "payloads/linux-$arch/packages.tsv"
	cmp "merged-sources/packages/$arch.manifest.json" "payloads/linux-$arch/manifest.json"
done
source_digest=$(go run ./cmd/sbxr-guest-artifact pack-source --version "$guest_version" \
	--dir merged-sources --guest-digest "$guest_digest" --out source-layout)
export SBXR_GUEST_DIGEST="$guest_digest" SBXR_GUEST_VERSION="$guest_version"
bash tasks/deps/prepare-release
export SBXR_SIGNED_MAIN_RECEIPT
SBXR_SIGNED_MAIN_RECEIPT="$(mktemp)"
trap 'rm -f -- "$SBXR_SIGNED_MAIN_RECEIPT"' EXIT
goreleaser release --clean "${args[@]}"
main="$(jq -er '[.[] | select(.type == "Binary" and .goos == "darwin" and .goarch == "arm64")]
	| if length == 1 then .[0].path else empty end' dist/artifacts.json)"
main_sha=$(sha256sum "$main" | cut -d ' ' -f 1)
signed_sha=$(cut -d ' ' -f 1 "$SBXR_SIGNED_MAIN_RECEIPT")
[[ $main_sha == "$signed_sha" ]]
version="$(jq -er .version dist/metadata.json)"
[[ -z "$tag" || "$tag" == "v$version" ]]
mise run release-check dist "$version" >candidate/archives.json
sha="$(jq -er --arg name "sbxr_${version}_darwin_arm64.tar.gz" '.[$name]' candidate/archives.json)"
mise run release:formula "$version" "$sha" >candidate/sbxr.rb
commit=$(git rev-parse HEAD)
formula_sha=$(sha256sum candidate/sbxr.rb | cut -d ' ' -f 1)
printf '%s  ghcr.io/albertsko/sbxr-guest:%s\n%s  ghcr.io/albertsko/sbxr-guest:%s-source\n' \
	"$guest_digest" "$guest_version" "$source_digest" "$guest_version" >candidate/guest-checksums.txt
(cd payloads && sha256sum linux-{amd64,arm64}/{kernel,root.ext4}) >>candidate/guest-checksums.txt
guest_checksums_sha=$(sha256sum candidate/guest-checksums.txt | cut -d ' ' -f 1)
guest_hashes=$(tail -n 4 candidate/guest-checksums.txt | jq -Rn \
	'[inputs | split("  ") | {(.[1]): .[0]}] | add')
jq -n --arg tag "$tag" --arg version "$version" --arg commit "$commit" \
	--arg formula "$formula_sha" \
	--arg guest "$guest_digest" --arg source "$source_digest" --arg guest_checksums "$guest_checksums_sha" \
	--argjson guest_hashes "$guest_hashes" --arg attempt "$GITHUB_RUN_ATTEMPT" \
	--arg run "$GITHUB_RUN_ID" --slurpfile archives candidate/archives.json \
	'{tag:$tag,version:$version,commit:$commit,run:$run,signer:"linux-rcodesign",
	attempt:$attempt,guest_digest:$guest,source_digest:$source,guest_hashes:$guest_hashes,
	guest_checksums_sha256:$guest_checksums,
	formula_sha256:$formula,archives:$archives[0]}' >candidate/record.json
rm candidate/archives.json
cp dist/*.tar.gz dist/checksums.txt candidate/
sha256sum candidate/record.json >>"$GITHUB_STEP_SUMMARY"
sbxr-build release-check-candidate candidate
