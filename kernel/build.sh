#!/usr/bin/env bash
set -euo pipefail

if [[ $HOME != "$PWD"/bin/kernel-???????? || $XDG_STATE_HOME != "$HOME/s" || $XDG_CONFIG_HOME != "$HOME/c" || $XDG_CACHE_HOME != "$HOME/i" ]]; then
	printf 'Run mise run kernel-lts to create an isolated build directory.\n' >&2
	exit 1
fi

archive="linux-$KERNEL_VERSION.tar.xz"
url="https://cdn.kernel.org/pub/linux/kernel/v${KERNEL_VERSION%%.*}.x/$archive"
curl -fsSL --proto '=https' --retry 3 "$url" -o "$HOME/$archive"
printf '%s  %s\n' "$KERNEL_SHA256" "$HOME/$archive" | shasum -a 256 -c -

bin/sbxr add build --from-registry "alpine@sha256:$KERNEL_BUILDER_SHA256" --cpu 4 --mem 6G --disk 8G
touch "$HOME/started"
bin/sbxr start build
guest=(bin/sbxr exec build --)
"${guest[@]}" apk add --no-cache build-base bash perl bc bison flex openssl-dev elfutils-dev linux-headers xz diffutils findutils coreutils
"${guest[@]}" tar -C / -xJf - <"$HOME/$archive"
cat kernel/common.config kernel/arm64.config | "${guest[@]}" sh -c 'cat >/arm64.config'
"${guest[@]}" bash -s -- "/linux-$KERNEL_VERSION" /arm64.config Image 4 <kernel/compile.sh
"${guest[@]}" cat "/linux-$KERNEL_VERSION/.config" >"$HOME/.config"
"${guest[@]}" cat "/linux-$KERNEL_VERSION/arch/arm64/boot/Image" >"$HOME/Image"
