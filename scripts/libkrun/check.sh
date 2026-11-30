#!/usr/bin/env bash
# Checks a built libkrun before it is packaged.
#
#   scripts/libkrun/check.sh <target> <library>
#
# It checks the architecture, the exported krun_* symbols, the dynamic
# dependencies, the glibc floor (Linux) or deployment target and signature
# (macOS), and that libkrun never opens a same-name libkrunfw canary.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh

[[ $# -eq 2 ]] || die "usage: scripts/libkrun/check.sh <target> <library>"
target="$1"
lib="$(cd -- "$(dirname -- "$2")" && pwd)/$(basename -- "$2")"
[[ -f "$lib" ]] || die "$lib does not exist"
[[ "$target" == "$(host_target)" ]] || die "check $target on a $target host, not $(host_target)"
require_env LIBKRUN_MACOS_MIN LIBKRUN_GLIBC_FLOOR

tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT

pass() {
	printf '    ok: %s\n' "$1"
}

# Fails when a line of $1 is not in the allowed list $2.
only_allowed() {
	local what="$1" got="$2" allowed="$3" line

	while read -r line; do
		[[ -n "$line" ]] || continue
		grep -qxF -- "$line" <<<"$allowed" || die "unexpected $what: $line"
	done <<<"$got"
}

check_exports() {
	local got="$1" want_file="scripts/libkrun/exports-${target%%-*}.txt"

	if ! diff -u "$want_file" - <<<"$got" >"$tmp/exports.diff"; then
		cat "$tmp/exports.diff" >&2
		die "exported krun_* symbols differ from $want_file. Review the diff and update the file if the change is intended."
	fi
	pass "exports match $want_file ($(wc -l <"$want_file" | tr -d ' ') symbols)"
}

check_darwin() {
	[[ "$(lipo -archs "$lib")" == arm64 ]] || die "architectures are $(lipo -archs "$lib"), want arm64"
	pass "architecture arm64"

	local header commands
	header="$(otool -hv "$lib")"
	grep -qw BUNDLE <<<"$header" || die "not a Mach-O bundle"
	commands="$(otool -l "$lib")"
	! grep -Eq 'cmd LC_(ID_DYLIB|RPATH)$' <<<"$commands" || die "bundle has an install name or rpath"
	pass "Mach-O bundle with no install name or rpath"

	local deps
	deps="$(otool -L "$lib" | tail -n +2 | awk '{print $1}')"
	only_allowed "dependency" "$deps" "/usr/lib/libSystem.B.dylib
/usr/lib/libiconv.2.dylib
/System/Library/Frameworks/Hypervisor.framework/Versions/A/Hypervisor"
	pass "dependencies: $(tr '\n' ' ' <<<"$deps")"

	local minos
	minos="$(vtool -show-build "$lib" | awk '$1 == "minos" {print $2}')"
	[[ "$minos" == "$LIBKRUN_MACOS_MIN" ]] || die "deployment target is $minos, want $LIBKRUN_MACOS_MIN"
	pass "deployment target $minos"

	codesign --verify --strict "$lib" || die "signature does not verify"
	local signature
	signature="$(codesign --display --verbose=2 "$lib" 2>&1)"
	grep -qx 'Signature=adhoc' <<<"$signature" || die "signature is not ad-hoc"
	pass "ad-hoc signature verifies"

	check_exports "$(nm -gU "$lib" | awk '$3 ~ /^_krun_/ {print substr($3, 2)}' | sort)"
}

check_linux() {
	local machine
	machine="$(readelf -h "$lib" | sed -n 's/^ *Machine: *//p')"
	case "$target:$machine" in
	linux-amd64:"Advanced Micro Devices X86-64" | linux-arm64:AArch64) ;;
	*) die "machine is $machine, want $target" ;;
	esac
	pass "machine $machine"

	local dynamic soname
	dynamic="$(readelf -dW "$lib")"
	soname="$(sed -n 's/.*(SONAME).*\[\(.*\)\]/\1/p' <<<"$dynamic")"
	[[ "$soname" == libkrun.so.1 ]] || die "SONAME is $soname"
	! grep -qE '\((RPATH|RUNPATH)\)' <<<"$dynamic" || die "library has an RPATH or RUNPATH"
	pass "SONAME $soname, no RPATH or RUNPATH"

	# glibc on x86-64 links the dynamic loader as a dependency for __tls_get_addr.
	local deps allowed="libc.so.6
libgcc_s.so.1"
	[[ "$target" == linux-amd64 ]] && allowed+=$'\nld-linux-x86-64.so.2'
	deps="$(sed -n 's/.*(NEEDED).*\[\(.*\)\]/\1/p' <<<"$dynamic")"
	only_allowed "dependency" "$deps" "$allowed"
	pass "dependencies: $(tr '\n' ' ' <<<"$deps")"

	local newest
	newest="$(readelf -W --dyn-syms "$lib" | grep -oE '@GLIBC_[0-9]+(\.[0-9]+)+' | sed 's/@GLIBC_//' | sort -uV | tail -n 1)"
	[[ -n "$newest" ]] || die "no versioned glibc symbols found"
	[[ "$(printf '%s\n%s\n' "$newest" "$LIBKRUN_GLIBC_FLOOR" | sort -V | tail -n 1)" == "$LIBKRUN_GLIBC_FLOOR" ]] ||
		die "needs glibc $newest, newer than the floor $LIBKRUN_GLIBC_FLOOR"
	pass "newest glibc symbol version $newest <= $LIBKRUN_GLIBC_FLOOR"

	check_exports "$(nm -D --defined-only "$lib" | awk '$3 ~ /^krun_/ {print $3}' | sort)"
}

# Runs the probe from the canary directory with the canary in the loader search paths.
run_probe() {
	(
		cd -- "$tmp/cwd"
		SBXR_CANARY_MARKER="$tmp/marker" \
			LD_LIBRARY_PATH="$tmp/search" \
			DYLD_LIBRARY_PATH="$tmp/search" \
			DYLD_FALLBACK_LIBRARY_PATH="$tmp/search" \
			"$tmp/probe" "$@"
	)
}

# Puts a same-name libkrunfw canary in the current directory, next to libkrun,
# and in the loader search paths. Its constructor writes a marker file.
check_canary() {
	local name cc_shared

	case "$target" in
	darwin-*)
		name=libkrunfw.5.dylib
		cc_shared=(-dynamiclib -install_name "$name")
		;;
	linux-*)
		name=libkrunfw.so.5
		cc_shared=(-shared -fPIC -Xlinker -soname -Xlinker "$name")
		;;
	esac

	mkdir -p "$tmp/cwd" "$tmp/lib" "$tmp/search"
	cc -O2 -Wall -Werror "${cc_shared[@]}" -o "$tmp/search/$name" scripts/libkrun/canary/libkrunfw.c
	cp "$tmp/search/$name" "$tmp/cwd/$name"
	cp "$tmp/search/$name" "$tmp/lib/$name"
	cp "$lib" "$tmp/lib/"
	cc -O2 -Wall -Werror -o "$tmp/probe" scripts/libkrun/canary/probe.c -ldl
	printf 'not a kernel\n' >"$tmp/kernel"
	printf 'not an initramfs\n' >"$tmp/initramfs"

	run_probe krun "$tmp/lib/$(basename -- "$lib")" "$tmp/kernel" "$tmp/initramfs" || die "the libkrun probe failed"
	[[ ! -e "$tmp/marker" ]] || die "libkrun loaded the libkrunfw canary"
	pass "krun_create_ctx, krun_set_kernel, and a firmware boot attempt never load $name"

	run_probe control "$name" || die "the control probe could not load the canary, so the canary test proves nothing"
	[[ -e "$tmp/marker" ]] || die "the control probe loaded $name without running its constructor"
	pass "control: a bare-name dlopen in the same setup loads the canary"
}

printf '==> Checking %s for %s\n' "$lib" "$target"
case "$target" in
darwin-*) check_darwin ;;
linux-*) check_linux ;;
esac
check_canary
