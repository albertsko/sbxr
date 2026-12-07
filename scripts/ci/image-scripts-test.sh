#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

# shellcheck disable=SC1091
source scripts/_lib.sh

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export IMAGE_TEST_LOG="$tmp/log"
export IMAGE_TEST_DIGEST=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
export IMAGE_TEST_ARM64_DIGEST=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
export PATH="$tmp:$PATH"
cat >"$tmp/docker" <<'DOCKER'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$@" END >>"$IMAGE_TEST_LOG"
if [[ $1 == buildx && $2 == imagetools && $3 == inspect ]]; then
	if [[ ${IMAGE_TEST_BAD_FINAL:-0} == 1 && $4 == *:sha-0123456789ab ]]; then
		printf 'latest\n'
		exit
	fi
	if [[ $4 == *-arm64 ]]; then
		printf '%s\n' "$IMAGE_TEST_ARM64_DIGEST"
		exit
	fi
	printf '%s\n' "$IMAGE_TEST_DIGEST"
fi
if [[ $1 == run && ${IMAGE_TEST_NOTICE_FAILURE:-0} == 1 ]]; then
	exit 1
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
bash scripts/ci/image-merge.sh "$tmp/amd64.tar" "$tmp/arm64.tar" "$sha" 20261207 >"$tmp/digest"
[[ $(cat "$tmp/digest") == "$IMAGE_TEST_DIGEST" ]] || die 'merge did not return immutable digest'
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
buildx
imagetools
inspect
ghcr.io/albertsko/sbxr-docker:sha-0123456789ab-amd64
--format
{{.Manifest.Digest}}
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
inspect
ghcr.io/albertsko/sbxr-docker:sha-0123456789ab-arm64
--format
{{.Manifest.Digest}}
END
buildx
imagetools
create
-t
ghcr.io/albertsko/sbxr-docker:sha-0123456789ab
-t
ghcr.io/albertsko/sbxr-docker:20261207
ghcr.io/albertsko/sbxr-docker@$IMAGE_TEST_DIGEST
ghcr.io/albertsko/sbxr-docker@$IMAGE_TEST_ARM64_DIGEST
END
buildx
imagetools
inspect
ghcr.io/albertsko/sbxr-docker:sha-0123456789ab
--format
{{.Manifest.Digest}}
END
ARGS
diff -u "$tmp/want" "$IMAGE_TEST_LOG"
if IMAGE_TEST_DIGEST=latest bash scripts/ci/image-merge.sh \
	"$tmp/amd64.tar" "$tmp/arm64.tar" "$sha" 20261207 >"$tmp/output" 2>&1; then
	die 'accepted malformed registry digest'
fi
grep -Fq 'invalid index digest' "$tmp/output"
if IMAGE_TEST_BAD_FINAL=1 bash scripts/ci/image-merge.sh \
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
--sbom=true
--provenance=mode=max
--output
type=oci,dest=$tmp/out/image-$arch.oci.tar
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
test -s /usr/share/sbxr/packages.tsv && test -s /usr/share/sbxr/LICENSES.md &&
set -- /usr/share/doc/*/copyright && test -s "\$1"
END
ARGS
	diff -u "$tmp/want" "$IMAGE_TEST_LOG"
done
if UBUNTU_IMAGE=test-ubuntu DOCKERFILE_SYNTAX=test-syntax IMAGE_TEST_NOTICE_FAILURE=1 \
	bash scripts/ci/image-build.sh amd64 "$tmp/out" >"$tmp/output" 2>&1; then
	die 'accepted missing image notices'
fi
printf 'PASS image build, merge, and promotion contracts\n'
