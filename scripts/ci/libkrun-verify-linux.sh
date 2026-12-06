#!/usr/bin/env bash
# Checks the native archive, then runs its candidate and CLI on the glibc floor without KVM.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh
[[ $# -eq 0 ]] || die "usage: scripts/ci/libkrun-verify-linux.sh"
target="$(host_target)"
[[ "$target" == linux-* ]] || die "the floor check requires a Linux host"
arch="${target#linux-}"
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT

archive_dir="$(pwd)/dist/libkrun/$target"
candidate="$tmp"
(cd "$archive_dir" && sha256sum --check --strict SHA256SUMS)
tar -xzf "$archive_dir/"*.tar.gz -C "$candidate" libkrun.so.1
# The runner can inspect a newer library, but only the floor container may load it.
scripts/libkrun/check.sh "$target" "$candidate/libkrun.so.1"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$candidate/sbxr" ./cmd/sbxr
cp scripts/libkrun/check-context.sh "$candidate/"
docker run --rm --pull always --platform "linux/$arch" -i -v "$candidate:/candidate:ro" -e LIBKRUN_GLIBC_FLOOR "${LIBKRUN_FLOOR_IMAGE:?Run through mise}" bash -s <<'BASH'
set -euo pipefail
apt-get update
apt-get install -y --no-install-recommends gcc libc6-dev
floor="$(getconf GNU_LIBC_VERSION)"
printf '%s\n' "$floor"
[[ "$floor" == "glibc $LIBKRUN_GLIBC_FLOOR" ]]
sha256sum /candidate/libkrun.so.1 /candidate/sbxr
version="$(/candidate/sbxr --version)"
printf '%s\n' "$version"
[[ "$version" == "sbxr version "* ]]
bash /candidate/check-context.sh /candidate/libkrun.so.1
printf 'PASS: context create/free on glibc %s\n' "$LIBKRUN_GLIBC_FLOOR"
BASH
