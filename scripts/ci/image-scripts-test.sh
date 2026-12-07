#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

# shellcheck disable=SC1091
source scripts/_lib.sh

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export IMAGE_TEST_LOG="$tmp/log"
export IMAGE_TEST_DIGEST=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
export IMAGE_TEST_INDEX_DIGEST=sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc
export IMAGE_TEST_ROOT="$tmp/root"
mkdir -p "$IMAGE_TEST_ROOT/share/sbxr" "$IMAGE_TEST_ROOT/share/doc/pkg" "$IMAGE_TEST_ROOT/share/doc/other"
printf 'pkg:arm64\t1\tpkg\nother\t2\tother\nshared\t1\tother\n' >"$IMAGE_TEST_ROOT/share/sbxr/packages.tsv"
ln -s other "$IMAGE_TEST_ROOT/share/doc/shared"
printf data >"$IMAGE_TEST_ROOT/share/doc/other/copyright"
printf data >"$IMAGE_TEST_ROOT/share/sbxr/LICENSES.md"
printf data >"$IMAGE_TEST_ROOT/share/doc/pkg/copyright"
export IMAGE_TEST_ARM64_DIGEST=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
export PATH="$tmp:$PATH"
cat >"$tmp/docker" <<'DOCKER'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == buildx && $2 == imagetools && $3 == create ]]; then
	while [[ $# -gt 0 ]]; do
		if [[ $1 == --metadata-file ]]; then
			digest=${IMAGE_TEST_FINAL_DIGEST:-$IMAGE_TEST_INDEX_DIGEST}
			{
				printf '{"containerimage.descriptor":{"mediaType":"application/vnd.oci.image.index.v1+json",'
				printf '"digest":"%s","size":4654},"image.name":"ghcr.io/albertsko/sbxr-docker"}\n' "$digest"
			} >"$2"
			printf '%s\n' --metadata-file METADATA >>"$IMAGE_TEST_LOG"
			shift 2
			continue
		fi
		printf '%s\n' "$1" >>"$IMAGE_TEST_LOG"
		shift
	done
	printf 'END\n' >>"$IMAGE_TEST_LOG"
	touch "$IMAGE_TEST_LOG.created"
	exit
fi
if [[ $1 == run ]]; then
	predicate=${!#}
	printf '%s\n' "${@:1:$#-1}" PREDICATE END >>"$IMAGE_TEST_LOG"
	predicate=${predicate//\/usr\/share/$IMAGE_TEST_ROOT/share}
	exec sh -ec "$predicate"
fi
printf '%s\n' "$@" END >>"$IMAGE_TEST_LOG"
if [[ $1 == push ]]; then
	digest=$IMAGE_TEST_DIGEST
	[[ ${!#} != *-arm64 ]] || digest=$IMAGE_TEST_ARM64_DIGEST
	printf 'The push refers to repository [ghcr.io/albertsko/sbxr-docker]\n'
	printf '%s: digest: %s size: 856\n' "${!#}" "$digest"
fi
if [[ $1 == buildx && $2 == imagetools && $3 == inspect ]]; then
	# A tag lookup after publication must not replace the operation result.
	digest=$IMAGE_TEST_INDEX_DIGEST
	[[ $4 != *-amd64 ]] || digest=$IMAGE_TEST_DIGEST
	[[ $4 != *-arm64 ]] || digest=$IMAGE_TEST_ARM64_DIGEST
	[[ ! -f $IMAGE_TEST_LOG.created ]] ||
		digest=sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd
	printf '%s\n' "$digest"
fi
DOCKER
chmod +x "$tmp/docker"

reject() {
	: >"$IMAGE_TEST_LOG"
	if bash "$@" >"$tmp/output" 2>&1; then
		die "accepted invalid input: $*"
	fi
	grep -Eq 'usage:|invalid|missing' "$tmp/output" || die "missing validation diagnostic: $*"
	[[ ! -s $IMAGE_TEST_LOG ]] || die "invoked Docker for invalid input: $*"
}

for script in image-build image-merge image-promote; do
	[[ -f scripts/ci/$script.sh ]] || die "missing scripts/ci/$script.sh"
done
reject scripts/ci/image-build.sh invalid "$tmp/out"
reject scripts/ci/image-build.sh amd64
reject scripts/ci/image-build.sh amd64 ''
reject scripts/ci/image-build.sh amd64 "$tmp/out" extra
sha=0123456789abcdef0123456789abcdef01234567
reject scripts/ci/image-merge.sh "$tmp/missing" "$tmp/missing" "$sha" 20261207
reject scripts/ci/image-merge.sh
touch "$tmp/amd64.tar" "$tmp/arm64.tar"
reject scripts/ci/image-merge.sh "$tmp/amd64.tar" "$tmp/missing" "$sha" 20261207
reject scripts/ci/image-merge.sh "$tmp/amd64.tar" "$tmp/arm64.tar" abc 20261207
reject scripts/ci/image-merge.sh "$tmp/amd64.tar" "$tmp/arm64.tar" "$sha" 2026-12-07
reject scripts/ci/image-merge.sh "$tmp/amd64.tar" "$tmp/arm64.tar" "$sha" 20261301
reject scripts/ci/image-merge.sh "$tmp/amd64.tar" "$tmp/arm64.tar" "$sha" 20260230
for digest in latest sha-abc sha256:abc "${IMAGE_TEST_DIGEST}x"; do
	reject scripts/ci/image-promote.sh "$digest"
done
reject scripts/ci/image-promote.sh
reject scripts/ci/image-promote.sh "$IMAGE_TEST_DIGEST" extra

: >"$IMAGE_TEST_LOG"
bash scripts/ci/image-promote.sh "$IMAGE_TEST_DIGEST" >"$tmp/digest"
cat >"$tmp/want" <<ARGS
buildx
imagetools
create
-t
ghcr.io/albertsko/sbxr-docker:latest
ghcr.io/albertsko/sbxr-docker@$IMAGE_TEST_DIGEST
END
ARGS
diff -u "$tmp/want" "$IMAGE_TEST_LOG"
[[ $(cat "$tmp/digest") == "$IMAGE_TEST_DIGEST" ]] || die 'promotion did not return candidate digest'

: >"$IMAGE_TEST_LOG"
rm -f "$IMAGE_TEST_LOG.created"
bash scripts/ci/image-merge.sh "$tmp/amd64.tar" "$tmp/arm64.tar" "$sha" 20261207 >"$tmp/digest" 2>"$tmp/progress"
[[ $(cat "$tmp/digest") == "$IMAGE_TEST_INDEX_DIGEST" ]] || die 'merge did not return immutable digest'
cat >"$tmp/want" <<ARGS
load
--input
$tmp/amd64.tar
END
tag
sbxr-docker:ci-amd64
ghcr.io/albertsko/sbxr-docker:sha-0123456789ab-amd64
END
push
ghcr.io/albertsko/sbxr-docker:sha-0123456789ab-amd64
END
load
--input
$tmp/arm64.tar
END
tag
sbxr-docker:ci-arm64
ghcr.io/albertsko/sbxr-docker:sha-0123456789ab-arm64
END
push
ghcr.io/albertsko/sbxr-docker:sha-0123456789ab-arm64
END
buildx
imagetools
create
--metadata-file
METADATA
-t
ghcr.io/albertsko/sbxr-docker:sha-0123456789ab
-t
ghcr.io/albertsko/sbxr-docker:20261207
ghcr.io/albertsko/sbxr-docker@$IMAGE_TEST_DIGEST
ghcr.io/albertsko/sbxr-docker@$IMAGE_TEST_ARM64_DIGEST
END
ARGS
diff -u "$tmp/want" "$IMAGE_TEST_LOG"
if IMAGE_TEST_DIGEST=latest bash scripts/ci/image-merge.sh \
	"$tmp/amd64.tar" "$tmp/arm64.tar" "$sha" 20261207 >"$tmp/output" 2>&1; then
	die 'accepted malformed registry digest'
fi
grep -Fq 'invalid index digest' "$tmp/output"
if IMAGE_TEST_FINAL_DIGEST=latest bash scripts/ci/image-merge.sh \
	"$tmp/amd64.tar" "$tmp/arm64.tar" "$sha" 20261207 >"$tmp/output" 2>&1; then
	die 'accepted malformed merged index digest'
fi
grep -Fq 'invalid index digest' "$tmp/output"

for arch in amd64 arm64; do
	: >"$IMAGE_TEST_LOG"
	UBUNTU_IMAGE=test-ubuntu DOCKERFILE_SYNTAX=test-syntax bash scripts/ci/image-build.sh "$arch" "$tmp/out"
	cat >"$tmp/want" <<ARGS
buildx
build
--file
images/Dockerfile
--platform
linux/$arch
--build-arg
UBUNTU_IMAGE=test-ubuntu
--build-arg
BUILDKIT_SYNTAX=test-syntax
--tag
sbxr-docker:ci-$arch
--output
type=oci,dest=$tmp/out/image-$arch.oci.tar
--sbom=true
--provenance=mode=max
.
END
load
--input
$tmp/out/image-$arch.oci.tar
END
run
--rm
--network=none
--entrypoint
sh
sbxr-docker:ci-$arch
-ec
PREDICATE
END
ARGS
	diff -u "$tmp/want" "$IMAGE_TEST_LOG"
done
for notice in share/sbxr/packages.tsv share/sbxr/LICENSES.md share/doc/pkg/copyright share/doc/other/copyright; do
	mv "$IMAGE_TEST_ROOT/$notice" "$tmp/notice"
	for state in missing empty; do
		[[ $state != empty ]] || touch "$IMAGE_TEST_ROOT/$notice"
		if UBUNTU_IMAGE=test-ubuntu DOCKERFILE_SYNTAX=test-syntax \
			bash scripts/ci/image-build.sh amd64 "$tmp/out" >"$tmp/output" 2>&1; then
			die "accepted $state $notice"
		fi
	done
	mv "$tmp/notice" "$IMAGE_TEST_ROOT/$notice"
done
repo=$PWD
mkdir -p "$tmp/caller"
(cd "$tmp/caller" && UBUNTU_IMAGE=test-ubuntu DOCKERFILE_SYNTAX=test-syntax \
	bash "$repo/scripts/ci/image-build.sh" amd64 out)
[[ -d $tmp/caller/out ]] || die 'output directory resolved against repository instead of caller'
printf 'PASS image build, merge, and promotion contracts\n'
