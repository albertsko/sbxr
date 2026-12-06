#!/usr/bin/env bash
# Fail closed when the native build environment cannot be identified.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
[[ $# == 2 ]] || exit 2
producer=$1
target=$2
case "$producer:$target" in
kernel:amd64 | kernel:arm64 | libkrun:darwin-arm64 | libkrun:linux-amd64 | libkrun:linux-arm64) ;;
*) exit 2 ;;
esac
tmp=$(mktemp)
trap 'rm -f -- "$tmp"' EXIT
{
	printf '%s\n' "$producer" "$target"
	uname -s
	uname -m
	uname -r
	go version
	# Only versions used by these producers, not formatter/updater pins.
	grep -E '^(min_version|go) = ' mise.toml
	printf '%s\n' "${ImageOS:-}" "${ImageVersion:-}"
	printf '%s\n' "${CC:-}" "${CXX:-}" "${CFLAGS:-}" "${CPPFLAGS:-}" "${LDFLAGS:-}"
	case "$(uname -s)" in
	Darwin)
		sw_vers
		xcrun --show-sdk-path
		xcrun --show-sdk-version
		clang --version
		ld -v 2>&1
		;;
	Linux)
		cat /etc/os-release
		# Include installed headers, linker and compiler package revisions.
		dpkg-query -W
		if [[ $producer == kernel ]]; then
			/usr/bin/clang --version
			/usr/bin/ld.lld --version
		else
			[[ ${SBXR_NATIVE_CONTAINER_ID:-} == sha256:* ]]
			printf '%s\n' "$SBXR_NATIVE_CONTAINER_ID"
			gcc --version
			ld --version
		fi
		;;
	*) exit 1 ;;
	esac
	if [[ $producer == libkrun ]]; then
		grep '^rust = ' mise.toml
		rustc -vV
		# The immutable upstream commit identifies its Cargo.lock as well as source.
		find scripts/libkrun patches/libkrun tasks/libkrun internal/host/vmm -type f | LC_ALL=C sort
	else
		find scripts/guest-kernel internal/build cmd/sbxr-build -type f | LC_ALL=C sort
	fi
} >"$tmp"
paths=(scripts/ci/producer-key.sh scripts/_lib.sh go.mod go.sum)
if [[ $producer == libkrun ]]; then
	while IFS= read -r path; do paths+=("$path"); done < <(
		find scripts/libkrun patches/libkrun tasks/libkrun internal/host/vmm -type f | LC_ALL=C sort
	)
	paths+=(scripts/ci/libkrun-verify-linux.sh scripts/ci/libkrun-verify-darwin.sh)
else
	while IFS= read -r path; do paths+=("$path"); done < <(
		find scripts/guest-kernel internal/build cmd/sbxr-build -type f | LC_ALL=C sort
	)
	paths+=(scripts/ci/guest-kernel-install.sh scripts/ci/guest-kernel-parity.sh scripts/ci/guest-kernel-sections.sh
		e2e/testdata/kernel/check.sh)
fi
shasum -a 256 "${paths[@]}" >>"$tmp"
shasum -a 256 "$tmp" | cut -d ' ' -f 1
