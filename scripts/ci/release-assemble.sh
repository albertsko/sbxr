#!/usr/bin/env bash
set -euo pipefail
[[ $# == 3 ]] || {
	echo 'usage: release-assemble.sh <payloads-dir> <candidate-dir> <default-image-digest>' >&2
	exit 2
}
payloads=$(cd -- "$1" && pwd)
[[ ! -e $2 ]]
mkdir -p "$2"
candidate=$(cd -- "$2" && pwd)
digest=$3
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
tag=$(scripts/ci/release-tag.sh)
[[ ! -e THIRD-PARTY-NOTICES ]]

version=${tag#v}
export SBXR_RELEASE_STAGE SBXR_SIGNED_MAIN_RECEIPT
SBXR_RELEASE_STAGE=$(mktemp -d "$PWD/.release-stage.XXXXXX")
SBXR_SIGNED_MAIN_RECEIPT=$SBXR_RELEASE_STAGE/signed-main.sha256
notices=$PWD/THIRD-PARTY-NOTICES

trap 'rm -rf -- "$SBXR_RELEASE_STAGE" "$notices"' EXIT
for arch in amd64 arm64; do
	mkdir -p "bin/guest-tools/linux-$arch"
	cp -R "$payloads/guest-tools-$arch/." "bin/guest-tools/linux-$arch/"
	tasks/guest/build --arch "$arch" --out "$SBXR_RELEASE_STAGE/guest"
done
for target in darwin-arm64 linux-amd64 linux-arm64; do
	arch=${target#*-}
	library=$SBXR_RELEASE_STAGE/library-$target
	mkdir -p "$library"
	archive="$payloads/library-$target/libkrun-v${LIBKRUN_VERSION}-${LIBKRUN_REVISION}-$target.tar.gz"
	lib=libkrun.so.1
	[[ $target != darwin-arm64 ]] || lib=libkrun.1.dylib
	tar -xzf "$archive" -C "$library" -- "$lib" LICENSE
	out=$SBXR_RELEASE_STAGE/$target/libexec/sbxr
	mkdir -p "$out"
	cp "$library/$lib" "$out/"
	cp "$payloads/kernel-$arch/kernel" "$out/kernel"
	cp "$SBXR_RELEASE_STAGE/guest/linux-$arch/initramfs.cpio" "$out/"
	if [[ $target == darwin-arm64 ]]; then tasks/keychain-helper "$out/sbxr-keychain-helper"; fi
done
scripts/ci/collect-notices.sh "$notices" \
	"$SBXR_RELEASE_STAGE/library-darwin-arm64/LICENSE"
goreleaser release --clean --skip=publish,announce,validate
for target in darwin_arm64 linux_amd64 linux_arm64; do
	cp "dist/sbxr_${version}_$target.tar.gz" "$candidate/"
done
# Compare the signing receipt with the binary extracted from the final archive.
[[ -s $SBXR_SIGNED_MAIN_RECEIPT ]]
read -r signed_sha _ <"$SBXR_SIGNED_MAIN_RECEIPT"
[[ $signed_sha =~ ^[0-9a-f]{64}$ ]]
mkdir "$SBXR_RELEASE_STAGE/signed"
tar -xzf "$candidate/sbxr_${version}_darwin_arm64.tar.gz" -C "$SBXR_RELEASE_STAGE/signed" bin/sbxr
printf '%s  %s\n' "$signed_sha" "$SBXR_RELEASE_STAGE/signed/bin/sbxr" | shasum -a 256 -c -
archive_sha=$(shasum -a 256 "$candidate/sbxr_${version}_darwin_arm64.tar.gz" | cut -d ' ' -f1)
scripts/ci/release-formula.sh "$version" "$archive_sha" >"$candidate/sbxr.rb"
cp "$payloads/kernel-amd64/linux.tar.xz" "$candidate/linux-${GUEST_LINUX_VERSION}.tar.xz"
cmp "$payloads/kernel-amd64/linux.tar.xz" "$payloads/kernel-arm64/linux.tar.xz"
for arch in amd64 arm64; do
	cp "$payloads/kernel-$arch/kernel.config" "$candidate/kernel-$arch.config"
done
for source in "e2fsprogs-${GUEST_E2FSPROGS_VERSION}.tar.xz" "crun-${GUEST_CRUN_VERSION}.tar.gz" \
	"argp-standalone-${GUEST_ARGP_STANDALONE_VERSION}.tar.gz"; do
	cmp "$payloads/guest-tools-amd64/sources/$source" "$payloads/guest-tools-arm64/sources/$source"
	cp "$payloads/guest-tools-amd64/sources/$source" "$candidate/"
done
cp patches/crun/0001-exec-terminal-readiness.patch "$candidate/patches-crun-0001-exec-terminal-readiness.patch"
cp patches/libkrun/0001-disable-implicit-libkrunfw-lookup.patch \
	"$candidate/patches-libkrun-0001-disable-implicit-libkrunfw-lookup.patch"
checker=$PWD/scripts/ci/release-check-candidate.sh
signer=$(rcodesign --version)
cd "$candidate"
shasum -a 256 ./*.tar.* ./*.config ./*.patch | sed 's@  ./@  @' >checksums.txt
archives=$(awk '$2 ~ /^sbxr_/ {print $2, $1}' checksums.txt | jq -Rn '[inputs | split(" ") | {(.[0]): .[1]}] | add')
sources=$(awk '$2 !~ /^sbxr_/ {print $2, $1}' checksums.txt | jq -Rn '[inputs | split(" ") | {(.[0]): .[1]}] | add')
jq -n --arg tag "$tag" --arg version "$version" --arg commit "$GITHUB_SHA" \
	--arg run "$GITHUB_RUN_ID" --arg attempt "$GITHUB_RUN_ATTEMPT" --arg signer "$signer" \
	--arg digest "$digest" --arg formula "$(shasum -a 256 sbxr.rb | cut -d ' ' -f1)" \
	--argjson archives "$archives" --argjson sources "$sources" \
	'{tag:$tag,version:$version,commit:$commit,run:$run,attempt:$attempt,signer:$signer,
	default_image_digest:$digest,formula_sha256:$formula,archives:$archives,sources:$sources}' >record.json
printf 'Default image: ghcr.io/albertsko/sbxr-docker:latest@%s\n' "$digest" >release-notes.md
"$checker" "$candidate"
