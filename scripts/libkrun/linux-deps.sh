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

case "$(dpkg --print-architecture)" in
amd64)
	triple=x86_64-unknown-linux-gnu
	rustup_sha256="$LIBKRUN_RUSTUP_SHA256_LINUX_AMD64"
	;;
arm64)
	triple=aarch64-unknown-linux-gnu
	rustup_sha256="$LIBKRUN_RUSTUP_SHA256_LINUX_ARM64"
	;;
*) die "unsupported architecture: $(dpkg --print-architecture)" ;;
esac

export DEBIAN_FRONTEND=noninteractive

# The snapshot service is HTTPS only. Get the CA roots from the image's own archive first.
# It serves arm64 under ubuntu/ too, not under ubuntu-ports/.
apt-get -o Acquire::Retries=8 update -qq --error-on=any
apt-get -o Acquire::Retries=8 install -qq -y --no-install-recommends ca-certificates >/dev/null

snapshot="https://snapshot.ubuntu.com/ubuntu/$LIBKRUN_LINUX_APT_SNAPSHOT"
cat >/etc/apt/sources.list <<EOF
deb $snapshot jammy main universe
deb $snapshot jammy-updates main universe
deb $snapshot jammy-security main universe
EOF
apt-get -o Acquire::Retries=8 update -qq --error-on=any
apt-get -o Acquire::Retries=8 install -qq -y --no-install-recommends \
	binutils ca-certificates curl gcc git libc6-dev libclang-dev make >/dev/null

download "https://static.rust-lang.org/rustup/archive/$LIBKRUN_RUSTUP_VERSION/$triple/rustup-init" /tmp/rustup-init
verify_sha256 /tmp/rustup-init "$rustup_sha256"
chmod +x /tmp/rustup-init
/tmp/rustup-init -y --quiet --profile minimal --default-toolchain none --no-modify-path
rm -f /tmp/rustup-init
