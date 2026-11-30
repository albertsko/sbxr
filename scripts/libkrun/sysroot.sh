#!/usr/bin/env bash
# Builds the Debian arm64 sysroot that macOS needs to cross-compile libkrun's
# static guest init, from the pinned snapshot packages. Prints its path.
#
#   scripts/libkrun/sysroot.sh <dir>
#
# This replaces the libkrun Makefile's download of the mutable Debian index.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh

[[ $# -eq 1 ]] || die "usage: scripts/libkrun/sysroot.sh <dir>"
require_env LIBKRUN_DARWIN_SYSROOT_SNAPSHOT LIBKRUN_DARWIN_SYSROOT_DEBS
dir="$1"
stamp="$dir/.sbxr-sysroot"
want="$(printf '%s %s' "$LIBKRUN_DARWIN_SYSROOT_SNAPSHOT" "$LIBKRUN_DARWIN_SYSROOT_DEBS")"

if [[ -f "$stamp" && "$(cat -- "$stamp")" == "$want" ]]; then
	cd -- "$dir" && pwd
	exit 0
fi

rm -rf "$dir"
mkdir -p "$dir/.debs"
mirrors=(
	"https://snapshot.debian.org/archive/debian/$LIBKRUN_DARWIN_SYSROOT_SNAPSHOT"
	"https://deb.debian.org/debian"
	"https://archive.debian.org/debian"
)
while read -r path sum; do
	[[ -n "$path" ]] || continue

	deb="$dir/.debs/${path##*/}"
	found=false
	for mirror in "${mirrors[@]}"; do
		if download "$mirror/$path" "$deb"; then
			found=true
			break
		fi
	done
	[[ "$found" == true ]] || die "could not download $path from any Debian mirror"
	verify_sha256 "$deb" "$sum"

	data="$(ar t "$deb" | grep '^data\.tar\.')" || die "$deb has no data archive"
	(cd -- "$dir/.debs" && ar x "$deb" "$data")
	tar -xf "$dir/.debs/$data" -C "$dir"
	rm -f "$dir/.debs/$data" "$deb"
done <<<"$LIBKRUN_DARWIN_SYSROOT_DEBS"
rmdir "$dir/.debs"

printf '%s' "$want" >"$stamp"
cd -- "$dir" && pwd
