#!/usr/bin/env bash
set -euo pipefail
[[ $# == 2 ]] || {
	echo 'usage: deps-cache-key.sh <libkrun|kernel|guest-tools> <target-or-arch>' >&2
	exit 2
}
case "$1" in
libkrun)
	paths=(scripts/_lib.sh scripts/libkrun tasks/libkrun tasks/deps/libkrun patches/libkrun internal/host/vmm
		scripts/ci/libkrun-verify-darwin.sh scripts/ci/libkrun-verify-linux.sh)
	packages=(./cmd/sbxr)
	;;
kernel)
	paths=(scripts/guest-kernel internal/build cmd/sbxr-build
		scripts/ci/guest-kernel-install.sh scripts/ci/guest-kernel-parity.sh scripts/ci/guest-kernel-sections.sh)
	packages=(./cmd/sbxr-build ./internal/build/kernel/...)
	;;
guest-tools)
	paths=(scripts/guest-tools tasks/guest scripts/_lib.sh patches/crun internal/guest/install
		scripts/ci/guest-tools-sources.sh)
	packages=(./internal/guest/install)
	;;
*)
	echo "unknown dependency: $1" >&2
	exit 2
	;;
esac
repo=$(pwd -P)
arch=${2##*-}
go_dirs=$(CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go list -deps -test \
	-f '{{if .Module}}{{if .Module.Main}}{{.Dir}}{{end}}{{end}}' "${packages[@]}" |
	sed '/^$/d' | LC_ALL=C sort -u)
while IFS= read -r dir; do
	paths+=("${dir#"$repo/"}")
done <<<"$go_dirs"
{
	printf '%s\n' "$1" "$2"
	shasum -a 256 mise.toml go.mod go.sum scripts/ci/deps-cache-key.sh
	find "${paths[@]}" -type f -exec shasum -a 256 {} + | LC_ALL=C sort -u
} | shasum -a 256 | cut -d ' ' -f1
