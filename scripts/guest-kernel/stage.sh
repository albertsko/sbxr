#!/usr/bin/env bash
set -euo pipefail
umask 022

# Authenticate all inputs before exposing a source tree to Kbuild.
target=${1:?usage: stage.sh NEW_DIRECTORY}
scripts=$(cd "$(dirname "$0")" && pwd)
mkdir "$target"
cd "$target"
mkdir -m 700 keyhome
trap 'rm -rf keyhome' EXIT

fetch() {
	curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' --retry 3 "$1" -o "$2"
}

fetch "$KERNEL_SOURCE_URL" linux.tar.xz
fetch "${KERNEL_SOURCE_URL%.xz}.sign" linux.tar.sign
seed="https://raw.githubusercontent.com/smol-machines/libkrunfw/$KERNEL_SEED_COMMIT/config-libkrunfw"
fetch "${seed}_aarch64" arm64.seed
fetch "${seed}_x86_64" amd64.seed

printf '%s  %s\n' "$KERNEL_SOURCE_SHA256" linux.tar.xz "$KERNEL_SEED_SHA256_ARM64" arm64.seed \
	"$KERNEL_SEED_SHA256_AMD64" amd64.seed | shasum -a 256 -c -
xz -dc linux.tar.xz | gpgv --homedir "$PWD/keyhome" --keyring "$scripts/stable.gpg" \
	--status-fd 1 linux.tar.sign - >signature.status
awk -v signer="$KERNEL_SIGNER" '$1 == "[GNUPG:]" && $2 == "VALIDSIG" && $NF == signer { valid++ } END { exit valid != 1 }' signature.status

mkdir src
tar -xJf linux.tar.xz -C src --strip-components=1
