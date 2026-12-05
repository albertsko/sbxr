#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

case "${1:-build}" in
key)
	dir="$(mise run image:build --arch amd64 --print-dir)"
	printf 'key=image-linux-amd64-%s\n' "$(basename "$(dirname "$dir")")" >>"$GITHUB_OUTPUT"
	;;
build) mise run image:build --arch amd64 ;;
vm) SBXR_VM_PREPARE_ONLY=1 mise run test:vm ;;
pack)
	tar -C "$HOME/.cache/sbxr/deps" -cf "$RUNNER_TEMP/guest-image.tar" image
	;;
unpack)
	mkdir -p "$HOME/.cache/sbxr/deps"
	tar -C "$HOME/.cache/sbxr/deps" -xf "$RUNNER_TEMP/guest-image.tar"
	;;
*)
	printf 'unknown image action: %s\n' "$1" >&2
	exit 1
	;;
esac
