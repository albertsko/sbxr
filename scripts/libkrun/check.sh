#!/usr/bin/env bash
# Checks a built libkrun before it is packaged.
#
#   scripts/libkrun/check.sh <target> <library>
#
# It checks the architecture, the exported krun_* symbols, the dynamic
# dependencies, the glibc floor (Linux) or deployment target and signature
# (macOS), and the native Linux context's implicit firmware lookup.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh

[[ $# -eq 2 ]] || die "usage: scripts/libkrun/check.sh <target> <library>"
target="$1"
host="$(host_target)"
case "$target" in
darwin-arm64) [[ "$host" == darwin-arm64 ]] || die "darwin-arm64 requires a Darwin arm64 host" ;;
linux-amd64 | linux-arm64) [[ "$host" == linux-* ]] || die "$target requires a Linux host" ;;
*) die "unsupported target: $target" ;;
esac
lib="$(cd -- "$(dirname -- "$2")" && pwd)/$(basename -- "$2")"
[[ -f "$lib" ]] || die "$lib does not exist"
require_env LIBKRUN_MACOS_MIN LIBKRUN_GLIBC_FLOOR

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
	local got="$1" required symbol

	required="$(awk -v os="${target%%-*}" '
		!match($0, /symbol:"krun_[^"]+"/) { next }
		{
			symbol = substr($0, RSTART + 8, RLENGTH - 9)
			if (!match($0, /os:"[^"]+"/)) next
			systems = "," substr($0, RSTART + 4, RLENGTH - 5) ","
			if (index(systems, "," os ",")) print symbol
		}
	' internal/host/vmm/symbols.go)"
	[[ -n "$required" ]] || die "no required symbols for ${target%%-*}"
	while IFS= read -r symbol; do
		grep -qxF -- "$symbol" <<<"$got" || die "missing required symbol: $symbol"
	done <<<"$required"
	pass "required callable ABI exports present"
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
	newest="$(readelf -W --dyn-syms "$lib" | grep -oE '@GLIBC_[0-9]+(\.[0-9]+)+' |
		sed 's/@GLIBC_//' | sort -uV | tail -n 1)"
	[[ -n "$newest" ]] || die "no versioned glibc symbols found"
	[[ "$(printf '%s\n%s\n' "$newest" "$LIBKRUN_GLIBC_FLOOR" | sort -V | tail -n 1)" == "$LIBKRUN_GLIBC_FLOOR" ]] ||
		die "needs glibc $newest, newer than the floor $LIBKRUN_GLIBC_FLOOR"
	pass "newest glibc symbol version $newest <= $LIBKRUN_GLIBC_FLOOR"

	check_exports "$(readelf --dyn-syms -W "$lib" | awk '
		($5 == "GLOBAL" || $5 == "WEAK") && ($6 == "DEFAULT" || $6 == "PROTECTED") &&
		$7 != "UND" && $8 ~ /^krun_/ {print $8}
	' | sort)"
}

printf '==> Checking %s for %s\n' "$lib" "$target"
case "$target" in
darwin-*) check_darwin ;;
linux-*) check_linux ;;
esac
[[ "$target" == linux-* && "$target" == "$host" ]] || exit 0
scripts/libkrun/check-context.sh "$lib"
pass "context creation has no implicit firmware lookup"
