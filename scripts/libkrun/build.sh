#!/usr/bin/env bash
# Builds the pinned libkrun, checks it, and packages it.
#
#   scripts/libkrun/build.sh [--target <target>] [--src <libkrun checkout>] [--out <dir>]
#
# Without --src it fetches tag v$LIBKRUN_VERSION and verifies $LIBKRUN_COMMIT.
# With --src it builds the HEAD commit of a local checkout as version
# local-<commit>. Linux targets require a Linux host.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh

usage="usage: scripts/libkrun/build.sh [--target <target>] [--src <libkrun checkout>] [--out <dir>]"
src_override=""
out="dist/libkrun"
host="$(host_target)"
target="$host"
while (($# > 0)); do
	case "$1" in
	--target)
		[[ $# -ge 2 && -n "$2" ]] || die "$usage"
		target="$2"
		shift 2
		;;
	--src)
		[[ $# -ge 2 ]] || die "$usage"
		src_override="$(cd -- "$2" && pwd)"
		shift 2
		;;
	--out)
		[[ $# -ge 2 ]] || die "$usage"
		out="$2"
		shift 2
		;;
	*) die "$usage" ;;
	esac
done

validate_target "$target" "$host"
require_env LIBKRUN_VERSION LIBKRUN_REVISION LIBKRUN_COMMIT LIBKRUN_MACOS_MIN LIBKRUN_GLIBC_FLOOR
if [[ "$target" == linux-* ]]; then
	[[ "$(getconf GNU_LIBC_VERSION)" == "glibc $LIBKRUN_GLIBC_FLOOR" ]] ||
		die "build Linux libkrun inside ubuntu:26.04 with scripts/libkrun/linux.sh"
fi
repo="$(pwd)"
work="${LIBKRUN_WORK:-${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/libkrun-build}/$target"
src="$work/src"
mkdir -p "$work" "$out"
out="$(cd -- "$out" && pwd)"

printf '==> Fetching libkrun source\n'
rm -rf "$src"
if [[ -n "$src_override" ]]; then
	git clone --quiet --no-local -- "$src_override" "$src"
	version="local-$(git -C "$src" rev-parse --short=12 HEAD)"
else
	git init --quiet "$src"
	git -C "$src" fetch --quiet --depth 1 https://github.com/libkrun/libkrun.git "refs/tags/v$LIBKRUN_VERSION"
	commit="$(git -C "$src" rev-parse 'FETCH_HEAD^{commit}')"
	[[ "$commit" == "$LIBKRUN_COMMIT" ]] || die "tag v$LIBKRUN_VERSION points to $commit, but LIBKRUN_COMMIT is $LIBKRUN_COMMIT"
	git -C "$src" checkout --quiet --detach "$commit"
	version="v$LIBKRUN_VERSION-$LIBKRUN_REVISION"
fi

printf '==> Applying patches\n'
patch="$repo/patches/libkrun/0001-disable-implicit-libkrunfw-lookup.patch"
git -C "$src" apply --check "$patch" || die "$patch does not apply"
git -C "$src" apply "$patch"
printf '    %s\n' "${patch##*/}"

mise install rust
toolchain="$(mise where rust)"
export PATH="$toolchain/bin:$PATH"
unset RUSTFLAGS CARGO_ENCODED_RUSTFLAGS RUSTC_WRAPPER CARGO_BUILD_TARGET CARGO_TARGET_DIR
unset ZSTD_SYS_USE_PKG_CONFIG

printf '==> Building libkrun %s for %s\n' "$version" "$target"
(cd "$src" && cargo fetch --locked --quiet)
case "$target" in
darwin-*)
	export MACOSX_DEPLOYMENT_TARGET="$LIBKRUN_MACOS_MIN"
	(cd "$src" && cargo rustc --offline --locked --release -p libkrun \
		--no-default-features --features blk,net --crate-type staticlib)
	;;
linux-*)
	(cd "$src" && BZIP2_NO_PKG_CONFIG=1 cargo build --offline --locked --release -p libkrun \
		--no-default-features --features blk,net)
	;;
esac
git -C "$src" diff --quiet -- Cargo.lock || die "the build changed Cargo.lock"

printf '==> Staging\n'
stage="$work/stage"
rm -rf "$stage"
mkdir -p "$stage"
case "$target" in
darwin-*)
	lib="libkrun.1.dylib"
	clang -bundle -Wl,-force_load,"$src/target/release/libkrun.a" \
		-Wl,-dead_strip '-Wl,-exported_symbol,_krun_*' -framework Hypervisor -liconv -o "$stage/$lib"
	codesign --force --sign - "$stage/$lib"
	;;
linux-*)
	lib="libkrun.so.1"
	cp "$src/target/release/libkrun.so" "$stage/$lib"
	;;
esac
cp "$src/LICENSE" "$src/include/libkrun.h" "$stage/"

scripts/libkrun/check.sh "$target" "$stage/$lib"

printf '==> Packaging\n'
name="libkrun-$version-$target.tar.gz"
dest="$out/$target"
rm -rf "$dest"
mkdir -p "$dest"
tar -czf "$dest/$name" -C "$stage" "$lib" LICENSE libkrun.h
sum="$(sha256_of "$dest/$name")"
printf '%s  %s\n' "$sum" "$name" >"$dest/SHA256SUMS"

var="LIBKRUN_SHA256_$(tr '[:lower:]-' '[:upper:]_' <<<"$target")"
printf '\n%s\n%s = "%s"\n' "$dest/$name" "$var" "$sum"
