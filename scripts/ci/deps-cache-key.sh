#!/usr/bin/env bash
set -euo pipefail
[[ $# == 2 ]] || {
	echo 'usage: deps-cache-key.sh <libkrun|kernel|guest-tools> <target-or-arch>' >&2
	exit 2
}
case "$1" in
libkrun) paths=(scripts/_lib.sh scripts/libkrun tasks/libkrun tasks/deps/libkrun patches/libkrun internal/host/vmm
	scripts/ci/libkrun-verify-darwin.sh scripts/ci/libkrun-verify-linux.sh) ;;
kernel) paths=(scripts/guest-kernel internal/build cmd/sbxr-build
	scripts/ci/guest-kernel-install.sh scripts/ci/guest-kernel-parity.sh scripts/ci/guest-kernel-sections.sh) ;;
guest-tools) paths=(scripts/guest-tools tasks/guest scripts/_lib.sh patches/crun internal/guest/install
	scripts/ci/guest-tools-sources.sh) ;;
*)
	echo "unknown dependency: $1" >&2
	exit 2
	;;
esac
{
	printf '%s\n' "$1" "$2"
	shasum -a 256 mise.toml go.mod go.sum scripts/ci/deps-cache-key.sh
	find "${paths[@]}" -type f -print | LC_ALL=C sort | while IFS= read -r file; do
		shasum -a 256 "$file"
	done
} | shasum -a 256 | cut -d ' ' -f1
