#!/usr/bin/env bash
# Builds libkrun for Linux inside the pinned builder image through Docker.
# The Docker server's architecture selects the target. DOCKER_HOST may point
# to a remote daemon or a VM, because files move with docker cp, not mounts.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh

require_env LIBKRUN_LINUX_BUILDER LIBKRUN_LINUX_APT_SNAPSHOT
command -v docker >/dev/null || die "docker is required"
command -v go >/dev/null || die "Go is required to build the apt mirror relay"
out="dist/libkrun"
mkdir -p "$out"

env_args=()
while read -r name; do
	env_args+=(--env "$name")
done < <(compgen -e | grep '^LIBKRUN_')

tmp="$(mktemp -d)"
container="sbxr-libkrun-build-$$"
trap 'docker rm --force "$container" >/dev/null 2>&1 || true; rm -rf -- "$tmp"' EXIT

mkdir -p "$tmp/sbxr/scripts" "$tmp/sbxr/patches" "$tmp/sbxr/internal/host/vmm"
cp internal/host/vmm/symbols.go "$tmp/sbxr/internal/host/vmm/"
cp scripts/_lib.sh "$tmp/sbxr/scripts/"
cp -R scripts/libkrun "$tmp/sbxr/scripts/"
cp -R patches/libkrun "$tmp/sbxr/patches/"

docker create --name "$container" "${env_args[@]}" --workdir /sbxr "$LIBKRUN_LINUX_BUILDER" \
	bash -c 'scripts/libkrun/linux-deps.sh && PATH="$HOME/.cargo/bin:$PATH" scripts/libkrun/build.sh --out /out' >/dev/null
image="$(docker inspect --format '{{.Image}}' "$container")"
arch="$(docker image inspect --format '{{.Architecture}}' "$image")"
case "$arch" in
amd64 | arm64) ;;
*) die "unsupported builder architecture: $arch" ;;
esac
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$tmp/sbxr/apt-mirror" ./cmd/sbxr-apt-mirror
# The minimal Jammy image lacks CA roots. Bootstrap relay TLS without any live apt source.
ca_bundle="${SSL_CERT_FILE:-/etc/ssl/certs/ca-certificates.crt}"
[[ -f "$ca_bundle" ]] || ca_bundle=/etc/ssl/cert.pem
cp -L "$ca_bundle" "$tmp/sbxr/ca-certificates.crt"

cache="${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/apt-snapshot/jammy-snapshot.ubuntu.com/$LIBKRUN_LINUX_APT_SNAPSHOT"
mkdir -p "$cache" "$tmp/sbxr/apt-index"
cp -R "$cache/." "$tmp/sbxr/apt-index/"
docker cp "$tmp/sbxr/." "$container:/sbxr"
status=0
docker start --attach "$container" || status=$?
mkdir "$tmp/downloaded"
docker cp "$container:/sbxr/apt-index/." "$tmp/downloaded"
# Preserve complete indexes even if package downloads or compilation failed later.
rsync -r --ignore-existing --exclude='.fetch-*' "$tmp/downloaded/" "$cache/"
[[ "$status" == 0 ]] || die "the build failed in the container"

docker cp "$container:/out/." "$tmp/out"
for dir in "$tmp"/out/*/; do
	target="$(basename -- "$dir")"
	rm -rf "${out:?}/$target"
	mv "$dir" "$out/$target"
	printf 'Copied %s to %s\n' "$target" "$out/$target"
done
