#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
repo=$PWD
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
fail() {
	echo "FAIL: $*" >&2
	exit 1
}
reject() {
	if "$@" >"$temp/rejected" 2>&1; then fail "accepted $*"; fi
}
git init -q "$temp/git"
cd "$temp/git"
git config user.name Fixture
git config user.email fixture@example.com
git -c commit.gpgsign=false commit -qm initial --allow-empty
export GITHUB_REPOSITORY=albertsko/sbxr GITHUB_REF=refs/tags/v0.2.0
export GITHUB_SHA
GITHUB_SHA=$(git rev-parse HEAD)
git -c tag.gpgsign=false tag -a v0.2.0 -m release
bash "$repo/scripts/ci/release-tag.sh"
git tag -d v0.2.0 >/dev/null
git -c tag.gpgsign=false tag v0.2.0
reject bash "$repo/scripts/ci/release-tag.sh"
git -c tag.gpgsign=false tag -a v0.2.0-rc.1 -m prerelease
reject env GITHUB_REF=refs/tags/v0.2.0-rc.1 bash "$repo/scripts/ci/release-tag.sh"
git tag -d v0.2.0 >/dev/null
git -c tag.gpgsign=false tag -a v0.2.0 -m release
git -c commit.gpgsign=false commit -qm second --allow-empty
reject env GITHUB_SHA="$(git rev-parse HEAD)" bash "$repo/scripts/ci/release-tag.sh"
reject env GITHUB_REPOSITORY=other/sbxr bash "$repo/scripts/ci/release-tag.sh"
cd "$repo"
sha=$(printf archive | shasum -a 256 | cut -d ' ' -f1)
bash scripts/ci/release-formula.sh 0.2.0 "$sha" >"$temp/sbxr.rb"
ruby -c "$temp/sbxr.rb"
grep -Fq 'https://github.com/albertsko/sbxr/releases/download/v0.2.0/sbxr_0.2.0_darwin_arm64.tar.gz' "$temp/sbxr.rb"
grep -Fq "sha256 \"$sha\"" "$temp/sbxr.rb"
grep -Fq "$SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64" "$temp/sbxr.rb"
reject bash scripts/ci/release-formula.sh 0.2.0 invalid
candidate=$temp/candidate
mkdir -p "$candidate" "$temp/stage/bin" "$temp/stage/libexec/sbxr" \
	"$temp/stage/THIRD-PARTY-NOTICES/github.com/docker/cli" "$temp/stage/THIRD-PARTY-NOTICES/libkrun"
for file in bin/sbxr libexec/sbxr/kernel libexec/sbxr/initramfs.cpio LICENSE.md LICENSES.md \
	THIRD-PARTY-NOTICES/github.com/docker/cli/NOTICE THIRD-PARTY-NOTICES/libkrun/LICENSE; do
	printf fixture >"$temp/stage/$file"
done
sources=("linux-${GUEST_LINUX_VERSION}.tar.xz" kernel-amd64.config kernel-arm64.config
	"e2fsprogs-${GUEST_E2FSPROGS_VERSION}.tar.xz" "crun-${GUEST_CRUN_VERSION}.tar.gz"
	"argp-standalone-${GUEST_ARGP_STANDALONE_VERSION}.tar.gz"
	patches-crun-0001-exec-terminal-readiness.patch patches-libkrun-0001-disable-implicit-libkrunfw-lookup.patch)
for file in "${sources[@]}"; do printf source >"$candidate/$file"; done
for target in darwin_arm64 linux_amd64 linux_arm64; do
	lib=libkrun.so.1
	if [[ $target == darwin_arm64 ]]; then
		lib=libkrun.1.dylib
		cp "packaging/keychain-helper/v${SBXR_KEYCHAIN_HELPER_VERSION}/darwin-arm64/sbxr-keychain-helper" \
			"$temp/stage/libexec/sbxr/sbxr-keychain-helper"
	fi
	printf library >"$temp/stage/libexec/sbxr/$lib"
	tar -czf "$candidate/sbxr_0.2.0_$target.tar.gz" -C "$temp/stage" .
	rm -f "$temp/stage/libexec/sbxr/$lib" "$temp/stage/libexec/sbxr/sbxr-keychain-helper"
done
cp "$temp/sbxr.rb" "$candidate/sbxr.rb"
cd "$candidate"
shasum -a 256 ./*.tar.* ./*.config ./*.patch | sed 's@  ./@  @' >checksums.txt
archives=$(awk '$2 ~ /^sbxr_/ {print $2, $1}' checksums.txt | jq -Rn '[inputs | split(" ") | {(.[0]): .[1]}] | add')
sources_json=$(awk '$2 !~ /^sbxr_/ {print $2, $1}' checksums.txt |
	jq -Rn '[inputs | split(" ") | {(.[0]): .[1]}] | add')
jq -n --arg commit "$GITHUB_SHA" --arg sum "$(shasum -a 256 sbxr.rb | cut -d ' ' -f1)" \
	--argjson archives "$archives" --argjson sources "$sources_json" \
	'{tag:"v0.2.0",version:"0.2.0",commit:$commit,run:"1",attempt:"1",signer:"rcodesign",
	default_image_digest:("sha256:" + ("a" * 64)),formula_sha256:$sum,archives:$archives,sources:$sources}' >record.json
bash "$repo/scripts/ci/release-check-candidate.sh" "$candidate"
cp -R "$candidate" "$temp/valid"
rm "$candidate/crun-${GUEST_CRUN_VERSION}.tar.gz"
reject bash "$repo/scripts/ci/release-check-candidate.sh" "$candidate"
cp "$temp/valid/crun-${GUEST_CRUN_VERSION}.tar.gz" "$candidate/"
printf corrupt >>sbxr_0.2.0_linux_amd64.tar.gz
reject bash "$repo/scripts/ci/release-check-candidate.sh" "$candidate"
cp "$temp/valid/sbxr_0.2.0_linux_amd64.tar.gz" .
printf corrupt >>sbxr.rb
reject bash "$repo/scripts/ci/release-check-candidate.sh" "$candidate"
cp "$temp/valid/sbxr.rb" .
# Rehash the invalid archive so rejection must inspect its members.
rm "$temp/stage/LICENSES.md"
printf library >"$temp/stage/libexec/sbxr/libkrun.so.1"
tar -czf sbxr_0.2.0_linux_amd64.tar.gz -C "$temp/stage" .
sha=$(shasum -a 256 sbxr_0.2.0_linux_amd64.tar.gz | cut -d ' ' -f1)
jq --arg sha "$sha" '.archives["sbxr_0.2.0_linux_amd64.tar.gz"] = $sha' record.json >record.tmp
mv record.tmp record.json
shasum -a 256 ./*.tar.* ./*.config ./*.patch | sed 's@  ./@  @' >checksums.txt
reject bash "$repo/scripts/ci/release-check-candidate.sh" "$candidate"
echo 'release-assemble-test: PASS'
# External registry access is replaced at the docker command boundary.
mkdir "$temp/shim"
cat >"$temp/shim/docker" <<'DOCKER'
#!/usr/bin/env bash
set -euo pipefail
[[ $* == 'buildx imagetools inspect ghcr.io/albertsko/sbxr-docker:latest --format {{json .Manifest}}' ]]
printf '{"digest":"%s"}\n' "$FIXTURE_DIGEST"
DOCKER
chmod +x "$temp/shim/docker"
export REAL_GORELEASER
REAL_GORELEASER=$(command -v goreleaser)

export PATH="$temp/shim:$PATH"
export FIXTURE_DIGEST=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
[[ $(bash "$repo/scripts/ci/release-image-digest.sh") == "$FIXTURE_DIGEST" ]]
reject env FIXTURE_DIGEST=invalid bash "$repo/scripts/ci/release-image-digest.sh"
echo 'release-image-digest-test: PASS'
# Exercise assembly with real staging and archives, replacing only the build commands.
sandbox=$temp/repo
mkdir -p "$sandbox/scripts/ci" "$sandbox/tasks/guest" "$sandbox/packaging/homebrew" "$sandbox/patches"
cp "$repo"/scripts/ci/{release-*.sh,collect-notices.sh} "$sandbox/scripts/ci/"
cp "$repo"/packaging/homebrew/sbxr.rb.tmpl "$sandbox/packaging/homebrew/"
cp "$repo"/{go.mod,go.sum,LICENSE.md,LICENSES.md} "$sandbox/"
cp "$repo/.goreleaser.yaml" "$sandbox/"
mkdir -p "$sandbox/cmd/sbxr"
printf 'package main\nvar version string\nfunc main() {}\n' >"$sandbox/cmd/sbxr/main.go"
cat >"$sandbox/packaging/sign-darwin" <<'SIGN'
#!/usr/bin/env bash
set -euo pipefail
shasum -a 256 "$1" >"$SBXR_SIGNED_MAIN_RECEIPT"
SIGN
chmod +x "$sandbox/packaging/sign-darwin"

cp -R "$repo/patches/crun" "$repo/patches/libkrun" "$sandbox/patches/"
cp "$repo/tasks/keychain-helper" "$sandbox/tasks/"
cp -R "$repo/packaging/keychain-helper" "$sandbox/packaging/"
cp "$repo/scripts/_lib.sh" "$sandbox/scripts/"
cat >"$sandbox/tasks/guest/build" <<'BUILD'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == --arch && $3 == --out ]]
mkdir -p "$4/linux-$2"
printf initramfs >"$4/linux-$2/initramfs.cpio"
BUILD
cat >"$temp/shim/goreleaser" <<'BUILD'
#!/usr/bin/env bash
set -euo pipefail
[[ $* == 'release --clean --skip=publish,announce,validate' ]]
if [[ ${FIXTURE_RECEIPT:-valid} == valid ]]; then exec "$REAL_GORELEASER" "$@"; fi

mkdir -p dist
for target in darwin-arm64 linux-amd64 linux-arm64; do
	mkdir -p "$SBXR_RELEASE_STAGE/$target/bin"
	printf binary >"$SBXR_RELEASE_STAGE/$target/bin/sbxr"
	tar -czf "dist/sbxr_0.2.0_${target/-/_}.tar.gz" -C "$SBXR_RELEASE_STAGE/$target" . \
		-C "$PWD" LICENSE.md LICENSES.md THIRD-PARTY-NOTICES
	done
if [[ ${FIXTURE_RECEIPT:-valid} != missing ]]; then
	shasum -a 256 "$SBXR_RELEASE_STAGE/darwin-arm64/bin/sbxr" >"$SBXR_SIGNED_MAIN_RECEIPT"
fi
if [[ ${FIXTURE_RECEIPT:-valid} == corrupt ]]; then
	printf '%064d  binary\n' 0 >"$SBXR_SIGNED_MAIN_RECEIPT"
fi
BUILD
chmod +x "$sandbox/tasks/guest/build" "$temp/shim/goreleaser"
payloads=$temp/payloads
for target in darwin-arm64 linux-amd64 linux-arm64; do
	mkdir -p "$payloads/library-$target" "$temp/library"
	lib=libkrun.so.1
	[[ $target != darwin-arm64 ]] || lib=libkrun.1.dylib
	printf library >"$temp/library/$lib"
	printf license >"$temp/library/LICENSE"
	tar -czf "$payloads/library-$target/libkrun-v${LIBKRUN_VERSION}-${LIBKRUN_REVISION}-$target.tar.gz" \
		-C "$temp/library" "$lib" LICENSE
	rm "$temp/library/$lib"
done
for arch in amd64 arm64; do
	mkdir -p "$payloads/kernel-$arch" "$payloads/guest-tools-$arch/sources"
	for file in kernel kernel.config linux.tar.xz; do printf fixture >"$payloads/kernel-$arch/$file"; done
	for file in crun mke2fs inputs; do printf fixture >"$payloads/guest-tools-$arch/$file"; done
	for file in "${sources[@]}"; do
		case $file in crun-* | e2fsprogs-* | argp-*) cp "$temp/valid/$file" "$payloads/guest-tools-$arch/sources/" ;; esac
	done
done
cd "$sandbox"
git init -q
git remote add origin https://github.com/albertsko/sbxr.git

git config user.name Fixture
git config user.email fixture@example.com
git -c commit.gpgsign=false commit -qm initial --allow-empty
git -c tag.gpgsign=false tag -a v0.2.0 -m release
export GITHUB_SHA GITHUB_RUN_ID=1 GITHUB_RUN_ATTEMPT=1
GITHUB_SHA=$(git rev-parse HEAD)
bash scripts/ci/release-assemble.sh "$payloads" "$temp/assembled" "$FIXTURE_DIGEST"
bash scripts/ci/release-check-candidate.sh "$temp/assembled"
grep -Fq "$FIXTURE_DIGEST" "$temp/assembled/release-notes.md"
reject env FIXTURE_RECEIPT=missing bash scripts/ci/release-assemble.sh "$payloads" "$temp/no-receipt" "$FIXTURE_DIGEST"
reject env FIXTURE_RECEIPT=corrupt bash scripts/ci/release-assemble.sh "$payloads" "$temp/bad-receipt" "$FIXTURE_DIGEST"
echo 'release-assembly-integration-test: PASS'
