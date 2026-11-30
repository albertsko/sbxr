#!/usr/bin/env bash
# Builds the pinned libkrun for this host, checks it, and packages it.
#
#   scripts/libkrun/build.sh [--src <libkrun checkout>] [--out <dir>]
#
# Without --src it fetches tag v$LIBKRUN_VERSION and verifies $LIBKRUN_COMMIT.
# With --src it builds the HEAD commit of a local checkout as version
# local-<commit>. On Linux, run it inside the pinned builder (container.sh).
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh

usage="usage: scripts/libkrun/build.sh [--src <libkrun checkout>] [--out <dir>]"
src_override=""
out="dist/libkrun"
while (($# > 0)); do
	case "$1" in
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

require_env LIBKRUN_VERSION LIBKRUN_REVISION LIBKRUN_COMMIT LIBKRUN_RUST_VERSION LIBKRUN_MACOS_MIN LIBKRUN_GLIBC_FLOOR
repo="$(pwd)"
target="$(host_target)"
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
shopt -s nullglob
patches=("$repo"/patches/libkrun/*.patch)
shopt -u nullglob
[[ ${#patches[@]} -gt 0 ]] || die "no patches in patches/libkrun"
for patch in "${patches[@]}"; do
	decision="$(sed -n 's/^Decision: //p' "$patch")"
	[[ -n "$decision" && -f "$repo/$decision" ]] || die "$patch needs a 'Decision:' header that names an existing file"
	git -C "$src" apply --check "$patch" || die "$patch does not apply"
	git -C "$src" apply "$patch"
	printf '    %s\n' "${patch##*/}"
done

printf '==> Installing Rust %s\n' "$LIBKRUN_RUST_VERSION"
command -v rustup >/dev/null || die "rustup is required"
rustup toolchain install "$LIBKRUN_RUST_VERSION" --profile minimal --no-self-update >/dev/null
# Call the toolchain binaries directly so no rustup or mise shim picks another version.
toolchain_bin="$(dirname -- "$(rustup which --toolchain "$LIBKRUN_RUST_VERSION" cargo)")"
export PATH="$toolchain_bin:$PATH"
export RUSTUP_TOOLCHAIN="$LIBKRUN_RUST_VERSION"
export CARGO_HOME="$work/cargo"
unset RUSTFLAGS CARGO_ENCODED_RUSTFLAGS RUSTC_WRAPPER CARGO_BUILD_TARGET CARGO_TARGET_DIR
[[ "$(rustc --version)" == "rustc $LIBKRUN_RUST_VERSION "* ]] || die "rustc is $(rustc --version), want $LIBKRUN_RUST_VERSION"

make_args=(NET=1 BLK=1)
case "$target" in
darwin-*)
	export MACOSX_DEPLOYMENT_TARGET="$LIBKRUN_MACOS_MIN"
	# The embedded guest init is a static Linux binary. Link it with the toolchain's lld.
	lld_dir="$(rustc --print sysroot)/lib/rustlib/aarch64-apple-darwin/bin/gcc-ld"
	[[ -x "$lld_dir/ld.lld" ]] || die "Rust $LIBKRUN_RUST_VERSION has no ld.lld in $lld_dir"
	export PATH="$lld_dir:$PATH"
	make_args+=(SYSROOT_LINUX="$(scripts/libkrun/sysroot.sh "$work/sysroot")")
	make_args+=(-f Makefile -f "$repo/scripts/libkrun/bundle.mk" sbxr-staticlib)

	# The workspace build runs bindgen for krun-input, which libkrun does not link with NET=1 BLK=1.
	# Its build script needs libclang at run time. SIP strips DYLD_* from /usr/bin/make, so put
	# libclang in target/release, which cargo adds to the build script's library search path.
	developer="$(xcode-select -p)"
	libclang="$developer/Toolchains/XcodeDefault.xctoolchain/usr/lib/libclang.dylib"
	[[ -f "$libclang" ]] || libclang="$developer/usr/lib/libclang.dylib"
	[[ -f "$libclang" ]] || die "libclang.dylib not found in $developer. Install Xcode or the Command Line Tools."
	mkdir -p "$src/target/release"
	ln -sf "$libclang" "$src/target/release/libclang.dylib"
	;;
esac

printf '==> Building libkrun %s for %s\n' "$version" "$target"
(cd "$src" && cargo fetch --locked --quiet)
CARGO_NET_OFFLINE=true make -C "$src" "${make_args[@]}"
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
	cp "$src/target/release/libkrun.so.$LIBKRUN_VERSION" "$stage/$lib"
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
