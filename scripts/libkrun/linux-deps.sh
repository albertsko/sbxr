#!/usr/bin/env bash
# Installs the libkrun build dependencies inside the pinned Ubuntu builder:
# packages from the pinned Ubuntu snapshot, and the pinned rustup-init.
# Run it as root inside LIBKRUN_LINUX_BUILDER only.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh

require_env LIBKRUN_LINUX_APT_SNAPSHOT LIBKRUN_RUSTUP_VERSION LIBKRUN_RUSTUP_SHA256_LINUX_AMD64 LIBKRUN_RUSTUP_SHA256_LINUX_ARM64
[[ "$(id -u)" == 0 ]] || die "run this as root inside the builder container"
# shellcheck disable=SC1091
source /etc/os-release
[[ "$VERSION_CODENAME" == jammy ]] || die "the builder must be Ubuntu jammy, not $VERSION_CODENAME"

arch="$(dpkg --print-architecture)"
case "$arch" in
amd64)
	triple=x86_64-unknown-linux-gnu
	rustup_sha256="$LIBKRUN_RUSTUP_SHA256_LINUX_AMD64"
	;;
arm64)
	triple=aarch64-unknown-linux-gnu
	rustup_sha256="$LIBKRUN_RUSTUP_SHA256_LINUX_ARM64"
	;;
*) die "unsupported architecture: $arch" ;;
esac

export DEBIAN_FRONTEND=noninteractive

mirror_args=(-snapshot "$LIBKRUN_LINUX_APT_SNAPSHOT" -arch "$arch" -cache /sbxr/apt-index)
[[ "${LIBKRUN_BLOCK_SNAPSHOT_POOL:-0}" != 1 ]] || mirror_args+=(-block-snapshot-pool)
SSL_CERT_FILE=/sbxr/ca-certificates.crt /sbxr/apt-mirror "${mirror_args[@]}" &
mirror_pid=$!
trap 'kill "$mirror_pid" 2>/dev/null || true' EXIT
snapshot="http://127.0.0.1:18765/ubuntu/$LIBKRUN_LINUX_APT_SNAPSHOT"
cat >/etc/apt/sources.list <<EOF
deb $snapshot jammy main universe
deb $snapshot jammy-updates main universe
deb $snapshot jammy-security main universe
EOF
# The relay may finish several bounded upstream attempts before it can send a response.
apt=(apt-get -o Dir::Etc::sourceparts=- -o Acquire::Retries=8 -o Acquire::http::Timeout=600)
"${apt[@]}" update -qq --error-on=any
"${apt[@]}" install -qq -y --no-install-recommends \
	binutils ca-certificates curl gcc git libc6-dev libclang-dev make >/dev/null

download "https://static.rust-lang.org/rustup/archive/$LIBKRUN_RUSTUP_VERSION/$triple/rustup-init" /tmp/rustup-init
verify_sha256 /tmp/rustup-init "$rustup_sha256"
chmod +x /tmp/rustup-init
/tmp/rustup-init -y --quiet --profile minimal --default-toolchain none --no-modify-path
rm -f /tmp/rustup-init
