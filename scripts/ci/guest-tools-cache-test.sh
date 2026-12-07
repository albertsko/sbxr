#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
root=$PWD
export REAL_GO
REAL_GO=$(command -v go)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/tasks/guest" "$tmp/scripts/guest-tools" "$tmp/internal/guest/install" "$tmp/patches/crun" "$tmp/shim"
cp tasks/guest/{tools,build} "$tmp/tasks/guest/"
cp scripts/_lib.sh "$tmp/scripts/"
cp mise.toml go.mod go.sum "$tmp/"
cp scripts/guest-tools/{Dockerfile,inputs.sh} "$tmp/scripts/guest-tools/"
cp patches/crun/*.patch "$tmp/patches/crun/"
cp -R internal "$tmp/"
printf '#!/bin/sh\nexit 0\n' >"$tmp/tool"
chmod +x "$tmp/tool"
cat >"$tmp/shim/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
build) echo build >>"$FIXTURE/builds" ;;
rm | run) ;;
create) printf 'fixture\n' ;;
cp) cp "$FIXTURE/tool" "$3" ;;
*) exit 1 ;;
esac
STUB
cat >"$tmp/shim/go" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == list ]]; then
	exec "$REAL_GO" "$@"
fi
if [[ $1 == test ]]; then
	[[ $2 == -c && $3 == -o ]]
	: >"$4"
	exit
fi
[[ $1 == build ]]
package=${*: -1}
while [[ $1 != -o ]]; do shift; done
case $package in
./cmd/sbxr-build) cp "$FIXTURE/sbxr-build" "$2" ;;
./cmd/sbxr-guest) printf guest >"$2" ;;
*) exit 1 ;;
esac
STUB
cat >"$tmp/sbxr-build" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == initramfs ]]
while [[ $1 != --out ]]; do shift; done
printf initramfs >"$2"
STUB
chmod +x "$tmp/sbxr-build"
chmod +x "$tmp/shim/"*
export FIXTURE="$tmp"
export PATH="$tmp/shim:$PATH"
cd "$tmp"
LC_ALL=C SBXR_GUEST_TOOLS_SKIP_TESTS=0 tasks/guest/tools --arch arm64 >/dev/null
shasum -a 256 --check --status bin/guest-tools/linux-arm64/inputs
printf '\n' >>patches/crun/0001-exec-terminal-readiness.patch
if shasum -a 256 --check --status bin/guest-tools/linux-arm64/inputs; then
	printf '%s\n' 'FAIL: patch-only change kept the verified cache valid' >&2
	exit 1
fi
printf '%s\n' 'PASS: patch-only change invalidates the verified cache'
cp "$root/patches/crun/0001-exec-terminal-readiness.patch" patches/crun/
shasum -a 256 --check --status bin/guest-tools/linux-arm64/inputs

LC_ALL=en_US.UTF-8 tasks/guest/build --arch arm64 --out bin/guest >"$tmp/build.log"
[[ $(wc -l <"$tmp/builds" | tr -d ' ') == 1 ]] || {
	echo 'FAIL: complete manifest rebuilt verified tools' >&2
	exit 1
}
LC_ALL=C scripts/guest-tools/inputs.sh arm64 >"$tmp/c-inputs"
LC_ALL=en_US.UTF-8 scripts/guest-tools/inputs.sh arm64 >"$tmp/utf8-inputs"
cmp "$tmp/c-inputs" "$tmp/utf8-inputs"
printf '\n' >>internal/proto/guestapi/frame.go
scripts/guest-tools/inputs.sh arm64 >"$tmp/changed-inputs"
if cmp -s "$tmp/c-inputs" "$tmp/changed-inputs"; then
	echo 'FAIL: transitive Go input did not change receipt' >&2
	exit 1
fi
cp "$root/internal/proto/guestapi/frame.go" internal/proto/guestapi/frame.go
echo 'PASS: receipts are locale-stable and cover transitive Go inputs'
mkdir internal/archfixture
printf 'package archfixture\n' >internal/archfixture/archfixture.go
printf 'package install\n\nimport _ "github.com/albertsko/sbxr/internal/archfixture"\n' \
	>internal/guest/install/archfixture_amd64.go
scripts/guest-tools/inputs.sh amd64 >"$tmp/amd64-inputs"
scripts/guest-tools/inputs.sh arm64 >"$tmp/arm64-inputs"
grep -q ' internal/archfixture/archfixture.go$' "$tmp/amd64-inputs" || {
	echo 'FAIL: amd64 receipt missed an amd64-only Go input' >&2
	exit 1
}
if grep -q ' internal/archfixture/' "$tmp/arm64-inputs"; then
	echo 'FAIL: arm64 receipt includes an amd64-only Go input' >&2
	exit 1
fi
rm -r internal/archfixture internal/guest/install/archfixture_amd64.go
echo 'PASS: receipts follow the target architecture'
sed '$d' bin/guest-tools/linux-arm64/inputs >"$tmp/truncated"
mv "$tmp/truncated" bin/guest-tools/linux-arm64/inputs
shasum -a 256 --check --status bin/guest-tools/linux-arm64/inputs
tasks/guest/build --arch arm64 --out bin/guest >"$tmp/build.log"
[[ $(wc -l <"$tmp/builds" | tr -d ' ') == 2 ]] || {
	echo 'FAIL: truncated manifest reused verified tools' >&2
	exit 1
}
echo 'PASS: complete manifest reuses tools and truncated manifest rebuilds them'

SBXR_GUEST_TOOLS_SKIP_TESTS=1 tasks/guest/tools --arch arm64 >/dev/null
[[ ! -e bin/guest-tools/linux-arm64/inputs ]] || {
	printf '%s\n' 'FAIL: skipped tests published a validated stamp' >&2
	exit 1
}
printf '%s\n' 'PASS: skipped tests remove the validated stamp'
