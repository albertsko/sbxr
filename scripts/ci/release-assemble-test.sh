#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
repo=$PWD
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
export MISE_TRUSTED_CONFIG_PATHS="$temp"

fail() {
	echo "FAIL: $*" >&2
	exit 1
}
reject() {
	local reason=$1
	shift
	if "$@" >"$temp/rejected" 2>&1; then fail "accepted $*"; fi
	grep -Fq "$reason" "$temp/rejected" || {
		cat "$temp/rejected" >&2
		fail "expected rejection: $reason"
	}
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
reject 'release tag must be annotated' bash "$repo/scripts/ci/release-tag.sh"
git -c tag.gpgsign=false tag -a v0.2.0-rc.1 -m prerelease
reject 'release tag must be stable' env GITHUB_REF=refs/tags/v0.2.0-rc.1 bash "$repo/scripts/ci/release-tag.sh"
git tag -d v0.2.0 >/dev/null
git -c tag.gpgsign=false tag -a v0.2.0 -m release
git -c commit.gpgsign=false commit -qm second --allow-empty
reject 'release tag does not match GITHUB_SHA' env GITHUB_SHA="$(git rev-parse HEAD)" \
	bash "$repo/scripts/ci/release-tag.sh"
reject 'release repository must be albertsko/sbxr' env GITHUB_REPOSITORY=other/sbxr \
	bash "$repo/scripts/ci/release-tag.sh"

cd "$repo"
sha=$(printf archive | shasum -a 256 | cut -d ' ' -f1)
bash scripts/ci/release-formula.sh 0.2.0 "$sha" >"$temp/sbxr.rb"
ruby -c "$temp/sbxr.rb"
grep -Fq 'https://github.com/albertsko/sbxr/releases/download/v0.2.0/sbxr_0.2.0_darwin_arm64.tar.gz' "$temp/sbxr.rb"
grep -Fq "sha256 \"$sha\"" "$temp/sbxr.rb"
grep -Fq "$SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64" "$temp/sbxr.rb"
reject 'invalid archive SHA-256' bash scripts/ci/release-formula.sh 0.2.0 invalid

candidate=$temp/candidate
mkdir -p "$candidate" "$temp/stage/bin" "$temp/stage/libexec/sbxr" \
	"$temp/stage/THIRD-PARTY-NOTICES/github.com/docker/cli" "$temp/stage/THIRD-PARTY-NOTICES/libkrun"
for file in bin/sbxr libexec/sbxr/kernel libexec/sbxr/initramfs.cpio LICENSE.md LICENSES.md \
	THIRD-PARTY-NOTICES/github.com/docker/cli/NOTICE THIRD-PARTY-NOTICES/libkrun/LICENSE; do
	printf fixture >"$temp/stage/$file"
done
chmod +x "$temp/stage/bin/sbxr"
printf 'libkrun fixture license\n' >"$temp/libkrun-LICENSE"
bash scripts/ci/collect-notices.sh "$temp/stage/THIRD-PARTY-NOTICES" "$temp/libkrun-LICENSE"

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
reject "missing source: crun-${GUEST_CRUN_VERSION}.tar.gz" \
	bash "$repo/scripts/ci/release-check-candidate.sh" "$candidate"
cp "$temp/valid/crun-${GUEST_CRUN_VERSION}.tar.gz" "$candidate/"
printf corrupt >>sbxr_0.2.0_linux_amd64.tar.gz
reject 'sbxr_0.2.0_linux_amd64.tar.gz: FAILED' bash "$repo/scripts/ci/release-check-candidate.sh" "$candidate"
cp "$temp/valid/sbxr_0.2.0_linux_amd64.tar.gz" .
printf corrupt >>sbxr.rb
reject 'sbxr.rb: FAILED' bash "$repo/scripts/ci/release-check-candidate.sh" "$candidate"
cp "$temp/valid/sbxr.rb" .
printf library >"$temp/stage/libexec/sbxr/libkrun.so.1"
for damage in missing-license directory-license nonexec-host missing-notice rewritten-inventory; do
	cp -R "$temp/stage" "$temp/damaged"
	case $damage in
	missing-license)
		rm "$temp/damaged/LICENSES.md"
		reason='missing regular member: LICENSES.md'
		;;
	directory-license)
		rm "$temp/damaged/LICENSE.md"
		mkdir "$temp/damaged/LICENSE.md"
		reason='missing regular member: LICENSE.md'
		;;
	nonexec-host)
		chmod -x "$temp/damaged/bin/sbxr"
		reason='host binary is not executable'
		;;
	missing-notice)
		rm "$temp/damaged/THIRD-PARTY-NOTICES/github.com/coreos/go-systemd/v22/NOTICE"
		reason='notice inventory mismatch'
		;;
	rewritten-inventory)
		rm "$temp/damaged/THIRD-PARTY-NOTICES/github.com/coreos/go-systemd/v22/NOTICE"
		grep -Fv 'github.com/coreos/go-systemd/v22/NOTICE' \
			"$temp/damaged/THIRD-PARTY-NOTICES/inventory.sha256" >"$temp/inventory.sha256"
		mv "$temp/inventory.sha256" "$temp/damaged/THIRD-PARTY-NOTICES/inventory.sha256"
		reason='notice inventory mismatch'
		;;
	esac
	# Rehash each invalid archive so rejection must inspect its payload.
	tar -czf sbxr_0.2.0_linux_amd64.tar.gz -C "$temp/damaged" .
	sha=$(shasum -a 256 sbxr_0.2.0_linux_amd64.tar.gz | cut -d ' ' -f1)
	jq --arg sha "$sha" '.archives["sbxr_0.2.0_linux_amd64.tar.gz"] = $sha' record.json >record.tmp
	mv record.tmp record.json
	shasum -a 256 ./*.tar.* ./*.config ./*.patch | sed 's@  ./@  @' >checksums.txt
	reject "$reason" bash "$repo/scripts/ci/release-check-candidate.sh" "$candidate"
	rm -rf "$temp/damaged"
done
echo 'release-assemble-test: PASS'

# External registry access is replaced at the docker command boundary.
mkdir "$temp/shim"
cat >"$temp/shim/docker" <<'DOCKER'
#!/usr/bin/env bash
set -euo pipefail
if [[ $* == 'buildx imagetools inspect ghcr.io/albertsko/sbxr-docker:latest --format {{json .Manifest}}' ]]; then
	printf '{"digest":"%s"}\n' "$FIXTURE_DIGEST"
	exit
fi
[[ $* == "buildx imagetools inspect ghcr.io/albertsko/sbxr-docker@$FIXTURE_DIGEST --raw" ]]
case ${FIXTURE_MANIFEST:-index} in
index)
	echo '{"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[
	{"platform":{"os":"linux","architecture":"amd64"}}, {"platform":{"os":"linux","architecture":"arm64"}}]}'
	;;
single) echo '{"mediaType":"application/vnd.oci.image.manifest.v1+json"}' ;;
missing-arm64)
	echo '{"mediaType":"application/vnd.docker.distribution.manifest.list.v2+json","manifests":[
	{"platform":{"os":"linux","architecture":"amd64"}}]}'
	;;
esac
DOCKER
chmod +x "$temp/shim/docker"
export REAL_GORELEASER
REAL_GORELEASER=$(command -v goreleaser)

export PATH="$temp/shim:$PATH"
export FIXTURE_DIGEST=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
[[ $(bash "$repo/scripts/ci/release-image-digest.sh") == "$FIXTURE_DIGEST" ]]
reject 'invalid default image digest' env FIXTURE_DIGEST=invalid bash "$repo/scripts/ci/release-image-digest.sh"
for manifest in single missing-arm64; do
	reject 'default image must be an index with linux/amd64 and linux/arm64' env FIXTURE_MANIFEST="$manifest" \
		bash "$repo/scripts/ci/release-image-digest.sh"
done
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
mkdir -p "$sandbox/scripts/guest-tools" "$sandbox/internal/guest/install"
cp "$repo/mise.toml" "$sandbox/"
cp "$repo"/scripts/guest-tools/{Dockerfile,inputs.sh} "$sandbox/scripts/guest-tools/"
cp "$repo/tasks/guest/tools" "$sandbox/tasks/guest/"
cp "$repo"/internal/guest/install/*.go "$sandbox/internal/guest/install/"
cat >"$sandbox/tasks/guest/build" <<'BUILD'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == --arch && $3 == --out ]]
tools=bin/guest-tools/linux-$2
[[ -x $tools/crun && -x $tools/mke2fs ]] || { echo 'guest tools were not staged executable' >&2; exit 1; }
cmp "$tools/crun" "$FIXTURE_PAYLOADS/guest-tools-$2/crun"
cmp "$tools/mke2fs" "$FIXTURE_PAYLOADS/guest-tools-$2/mke2fs"
shasum -a 256 --check --status "$tools/inputs"
mkdir -p "$4/linux-$2"
printf initramfs >"$4/linux-$2/initramfs.cpio"
BUILD
cat >"$temp/shim/goreleaser" <<'BUILD'
#!/usr/bin/env bash
set -euo pipefail
[[ $* == 'release --clean --skip=publish,announce,validate' ]]
[[ $GORELEASER_CURRENT_TAG == v0.2.0 ]]
if [[ ${FIXTURE_RECEIPT:-real} == real ]]; then exec "$REAL_GORELEASER" "$@"; fi

mkdir -p dist
for target in darwin-arm64 linux-amd64 linux-arm64; do
	mkdir -p "$SBXR_RELEASE_STAGE/$target/bin"
	printf binary >"$SBXR_RELEASE_STAGE/$target/bin/sbxr"
	chmod +x "$SBXR_RELEASE_STAGE/$target/bin/sbxr"
	tar -czf "dist/sbxr_0.2.0_${target/-/_}.tar.gz" -C "$SBXR_RELEASE_STAGE/$target" bin libexec \
		-C "$PWD" LICENSE.md LICENSES.md THIRD-PARTY-NOTICES
done
case $FIXTURE_RECEIPT in
matching) shasum -a 256 "$SBXR_RELEASE_STAGE/darwin-arm64/bin/sbxr" >"$SBXR_SIGNED_MAIN_RECEIPT" ;;
corrupt) printf '%064d  binary\n' 0 >"$SBXR_SIGNED_MAIN_RECEIPT" ;;
missing) ;;
esac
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
	for file in crun mke2fs; do printf 'downloaded %s\n' "$file" >"$payloads/guest-tools-$arch/$file"; done
	(cd "$sandbox" && shasum -a 256 mise.toml go.mod go.sum scripts/guest-tools/Dockerfile tasks/guest/tools \
		scripts/guest-tools/inputs.sh patches/crun/*.patch internal/guest/install/*.go) \
		>"$payloads/guest-tools-$arch/inputs"
	chmod 0644 "$payloads/guest-tools-$arch/"{crun,mke2fs,inputs}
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
git -c tag.gpgsign=false tag -a v0.2.1 -m alternative
export GITHUB_SHA GITHUB_RUN_ID=1 GITHUB_RUN_ATTEMPT=1
GITHUB_SHA=$(git rev-parse HEAD)
export FIXTURE_PAYLOADS=$payloads
bash scripts/ci/release-assemble.sh "$payloads" "$temp/assembled" "$FIXTURE_DIGEST"
bash scripts/ci/release-check-candidate.sh "$temp/assembled"
grep -Fq "$FIXTURE_DIGEST" "$temp/assembled/release-notes.md"
env FIXTURE_RECEIPT=matching bash scripts/ci/release-assemble.sh "$payloads" "$temp/matching" "$FIXTURE_DIGEST"
reject 'missing signing receipt' env FIXTURE_RECEIPT=missing \
	bash scripts/ci/release-assemble.sh "$payloads" "$temp/no-receipt" "$FIXTURE_DIGEST"
[[ ! -e $temp/no-receipt ]]
reject 'signed/bin/sbxr: FAILED' env FIXTURE_RECEIPT=corrupt \
	bash scripts/ci/release-assemble.sh "$payloads" "$temp/retry" "$FIXTURE_DIGEST"
[[ ! -e $temp/retry ]]
env FIXTURE_RECEIPT=matching bash scripts/ci/release-assemble.sh "$payloads" "$temp/retry" "$FIXTURE_DIGEST"

for input in crun mke2fs inputs; do
	mkdir -p bin/guest-tools/linux-amd64
	cp "$payloads/guest-tools-amd64/"{crun,mke2fs,inputs} bin/guest-tools/linux-amd64/
	mv "$payloads/guest-tools-amd64/$input" "$temp/$input"
	reject "missing guest tool input: amd64/$input" env FIXTURE_RECEIPT=matching \
		bash scripts/ci/release-assemble.sh "$payloads" "$temp/missing-$input" "$FIXTURE_DIGEST"
	[[ ! -e bin/guest-tools/linux-amd64 && ! -e $temp/missing-$input ]]
	mv "$temp/$input" "$payloads/guest-tools-amd64/$input"
done
cp "$payloads/guest-tools-amd64/inputs" "$temp/complete-inputs"
sed '$d' "$temp/complete-inputs" >"$payloads/guest-tools-amd64/inputs"
shasum -a 256 --check --status "$payloads/guest-tools-amd64/inputs"
reject 'guest tool inputs do not match checkout: amd64' env FIXTURE_RECEIPT=matching \
	bash scripts/ci/release-assemble.sh "$payloads" "$temp/truncated-inputs" "$FIXTURE_DIGEST"
[[ ! -e $temp/truncated-inputs ]]
cp "$temp/complete-inputs" "$payloads/guest-tools-amd64/inputs"

printf '%064d  LICENSE.md\n' 0 >"$payloads/guest-tools-amd64/inputs"
reject 'guest tool inputs do not match checkout: amd64' env FIXTURE_RECEIPT=matching \
	bash scripts/ci/release-assemble.sh "$payloads" "$temp/bad-inputs" "$FIXTURE_DIGEST"
echo 'release-assembly-integration-test: PASS'
