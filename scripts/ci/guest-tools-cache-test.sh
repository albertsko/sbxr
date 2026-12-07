#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
root=$PWD
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/tasks/guest" "$tmp/scripts/guest-tools" "$tmp/internal/guest/install" "$tmp/patches/crun" "$tmp/shim"
cp tasks/guest/tools "$tmp/tasks/guest/"
cp scripts/_lib.sh "$tmp/scripts/"
cp mise.toml go.mod go.sum "$tmp/"
cp scripts/guest-tools/Dockerfile "$tmp/scripts/guest-tools/"
cp patches/crun/*.patch "$tmp/patches/crun/"
cp internal/guest/install/*.go "$tmp/internal/guest/install/"
printf '#!/bin/sh\nexit 0\n' >"$tmp/tool"
chmod +x "$tmp/tool"
cat >"$tmp/shim/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
build | rm | run) ;;
create) printf 'fixture\n' ;;
cp) cp "$FIXTURE/tool" "$3" ;;
*) exit 1 ;;
esac
STUB
cat >"$tmp/shim/go" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == test && $2 == -c && $3 == -o ]]
: >"$4"
STUB
chmod +x "$tmp/shim/"*
export FIXTURE="$tmp"
export PATH="$tmp/shim:$PATH"
cd "$tmp"
SBXR_GUEST_TOOLS_SKIP_TESTS=0 tasks/guest/tools --arch arm64 >/dev/null
shasum -a 256 --check --status bin/guest-tools/linux-arm64/inputs
printf '\n' >>patches/crun/0001-exec-terminal-readiness.patch
if shasum -a 256 --check --status bin/guest-tools/linux-arm64/inputs; then
	printf '%s\n' 'FAIL: patch-only change kept the verified cache valid' >&2
	exit 1
fi
printf '%s\n' 'PASS: patch-only change invalidates the verified cache'
cp "$root/patches/crun/0001-exec-terminal-readiness.patch" patches/crun/
shasum -a 256 --check --status bin/guest-tools/linux-arm64/inputs
SBXR_GUEST_TOOLS_SKIP_TESTS=1 tasks/guest/tools --arch arm64 >/dev/null
[[ ! -e bin/guest-tools/linux-arm64/inputs ]] || {
	printf '%s\n' 'FAIL: skipped tests published a validated stamp' >&2
	exit 1
}
printf '%s\n' 'PASS: skipped tests remove the validated stamp'
