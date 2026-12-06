#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/scripts/ci" "$tmp/scripts/libkrun" "$tmp/internal/host/vmm"
cp scripts/ci/libkrun-verify-linux.sh "$tmp/scripts/ci/"
cp scripts/_lib.sh "$tmp/scripts/"
cp scripts/libkrun/{_lib,check,inputs}.sh "$tmp/scripts/libkrun/"
cp internal/host/vmm/symbols.go "$tmp/internal/host/vmm/"
export FIXTURE="$tmp"
export LIBKRUN_MACOS_MIN=14.0 LIBKRUN_GLIBC_FLOOR=2.39
# Keep archive extraction and checksum checks real. Stub linking metadata and native execution.
# REAL_READELF also exercises the real ELF header parser when binutils is available locally.
cat >"$tmp/bin/uname" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 != -s ]] || { echo Linux; exit 0; }
echo "${FIXTURE_ARCH:-aarch64}"
STUB
cat >"$tmp/bin/readelf" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
-h)
	[[ -z ${REAL_READELF:-} ]] || exec "$REAL_READELF" "$@"
	machine="$(od -An -tu1 -j18 -N1 "$2" | tr -d ' ')"
	[[ $machine != 62 ]] || { echo 'Machine: Advanced Micro Devices X86-64'; exit 0; }
	[[ $machine == 183 ]]
	echo 'Machine: AArch64'
	;;
-dW) echo '(SONAME) Library soname: [libkrun.so.1]' ;;
-W) echo "malloc@GLIBC_${FIXTURE_GLIBC:-2.39}" ;;
--dyn-syms)
	awk 'match($0, /symbol:"krun_[^"]+"/) {
		print "1: 0 0 FUNC GLOBAL DEFAULT 1 " substr($0, RSTART + 8, RLENGTH - 9)
	}' "$FIXTURE/internal/host/vmm/symbols.go"
	;;
*) exit 1 ;;
esac
STUB
cat >"$tmp/bin/go" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $* == 'build -o '* ]]
touch "$3"
STUB
cat >"$tmp/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
arch=arm64
[[ ${FIXTURE_ARCH:-aarch64} != x86_64 ]] || arch=amd64
[[ $* == *"--platform linux/$arch "* ]]
[[ $* == *" $LIBKRUN_FLOOR_IMAGE "* ]]
touch "$FIXTURE/runtime"
STUB
printf '#!/usr/bin/env bash\nset -euo pipefail\nexit 0\n' >"$tmp/scripts/libkrun/check-context.sh"
chmod +x "$tmp/bin/"* "$tmp/scripts/libkrun/"*.sh
export PATH="$tmp/bin:$PATH"

package() {
	local machine="$2" dir="$tmp/dist/libkrun/$1"
	mkdir -p "$dir"
	# ELF64 little-endian shared-object header. Only e_machine differs.
	{
		printf '\177ELF\002\001\001\000\000\000\000\000\000\000\000\000\003\000'
		printf '%b' "$machine"
		printf '\000\001\000\000\000'
		dd if=/dev/zero bs=1 count=28 2>/dev/null
		printf '\100\000'
		dd if=/dev/zero bs=1 count=10 2>/dev/null
	} >"$dir/libkrun.so.1"
	tar -czf "$dir/fixture.tar.gz" -C "$dir" libkrun.so.1
	(cd "$dir" && shasum -a 256 fixture.tar.gz >SHA256SUMS)
}

package linux-arm64 '\076'
result=0
"$BASH" "$tmp/scripts/ci/libkrun-verify-linux.sh" >"$tmp/log" 2>&1 || result=$?
if [[ $result == 0 ]] || ! grep -q 'want linux-arm64' "$tmp/log"; then
	echo 'FAIL: checksum-consistent arm64 archive with amd64 ELF was not rejected' >&2
	cat "$tmp/log" >&2
	exit 1
fi
[[ ! -f "$tmp/runtime" ]]
echo 'PASS: wrong-architecture ELF rejected before native runtime'

package linux-arm64 '\267'
"$BASH" "$tmp/scripts/ci/libkrun-verify-linux.sh" >"$tmp/log" 2>&1
[[ -f "$tmp/runtime" ]]
echo 'PASS: native archive accepts GLIBC_2.39'
rm "$tmp/runtime"
result=0
FIXTURE_GLIBC=2.40 "$BASH" "$tmp/scripts/ci/libkrun-verify-linux.sh" >"$tmp/log" 2>&1 || result=$?
[[ $result != 0 && ! -f "$tmp/runtime" ]]
grep -q 'newer than the floor 2.39' "$tmp/log"
echo 'PASS: GLIBC_2.40 rejected before runtime'
package linux-amd64 '\076'
FIXTURE_ARCH=x86_64 "$BASH" "$tmp/scripts/ci/libkrun-verify-linux.sh" >"$tmp/log" 2>&1
[[ -f "$tmp/runtime" ]]
echo 'PASS: amd64 verifies its own archive'

printf 'corrupt' >>"$tmp/dist/libkrun/linux-arm64/fixture.tar.gz"
rm "$tmp/runtime"
result=0
"$BASH" "$tmp/scripts/ci/libkrun-verify-linux.sh" >"$tmp/log" 2>&1 || result=$?
[[ $result != 0 && ! -f "$tmp/runtime" ]]
grep -q 'FAILED' "$tmp/log"
echo 'PASS: corrupt arm64 checksum rejected before native runtime'
# The shared build/check rule must reject a cross-architecture target.
# shellcheck disable=SC1091
source scripts/_lib.sh
# shellcheck disable=SC1091
source scripts/libkrun/_lib.sh
if (validate_target linux-arm64 linux-amd64) >"$tmp/log" 2>&1; then
	echo 'FAIL: cross-architecture target accepted' >&2
	exit 1
fi
echo 'PASS: shared target rule requires native architecture'
