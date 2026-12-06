#!/usr/bin/env bash
# Integration check: needs a native Linux Docker daemon and a writable bind mount.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
tmp="$(mktemp -d)"
cleanup() {
	docker run --rm -v "$tmp:/fixture" "${LIBKRUN_BUILD_IMAGE:?Run through mise}" \
		chown -R --reference=/fixture /fixture/work
	rm -rf -- "$tmp"
}
trap cleanup EXIT
mkdir -p "$tmp/work/scripts/libkrun"
cp scripts/libkrun/linux.sh "$tmp/work/scripts/libkrun/"
cp mise.toml "$tmp/work/"
# A non-root owner inside the container exercises rootful and rootless UID mappings.
docker run --rm -v "$tmp:/fixture" "${LIBKRUN_BUILD_IMAGE:?Run through mise}" chown 1234:2345 /fixture/work
bash "$tmp/work/scripts/libkrun/linux.sh" bash -c \
	'mkdir -p dist/libkrun/test; printf "candidate\n" >dist/libkrun/test/archive'
docker run --rm -v "$tmp/work:/work" "${LIBKRUN_BUILD_IMAGE:?Run through mise}" bash -c '
set -euo pipefail
want="$(stat -c %u:%g /work)"
for path in /work/dist /work/dist/libkrun /work/dist/libkrun/test /work/dist/libkrun/test/archive; do
	got="$(stat -c %u:%g "$path")"
	[[ "$got" == "$want" ]] || { echo "FAIL: $path owner $got, want $want" >&2; exit 1; }
done
echo "PASS: archive and output directories retain checkout ownership $want"
'
