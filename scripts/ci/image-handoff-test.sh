#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin"
cat >"$work/bin/mise" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
echo 'unexpected build' >&2
exit 42
SH
chmod +x "$work/bin/mise"
export PATH="$work/bin:$PATH" XDG_CACHE_HOME="$work/cache" SBXR_VM_PREPARED=1
PREPARED=$(bash scripts/image-dir.sh arm64)
export PREPARED
mkdir -p "$PREPARED"
if bash scripts/ci/vm-image.sh arm64 >"$work/out" 2>"$work/error"; then
	echo 'FAIL accepted missing prepared image' >&2
	exit 1
fi
grep -q 'prepared VM image is missing' "$work/error"
printf 'prepared root\n' >"$PREPARED/root.ext4"
for file in kernel initramfs.cpio manifest.json packages.tsv kernel-NOTICE.txt THIRD-PARTY.md; do
	printf fixture >"$PREPARED/$file"
done
(cd "$PREPARED" && sha256sum ./* >SHA256SUMS)
result=$(bash scripts/ci/vm-image.sh arm64)
[[ "$result" == "$PREPARED" ]]
printf 'changed root\n' >"$PREPARED/root.ext4"
if bash scripts/ci/vm-image.sh arm64 >"$work/out" 2>"$work/error"; then
	echo 'FAIL accepted changed prepared image' >&2
	exit 1
fi
echo 'PASS prepared VM image consumed without a solve; missing and corrupt output rejected'

# Run the real image task in a disposable checkout, with slow producers replaced at their CLI boundaries.
repo="$work/repo"
mkdir -p "$repo"/{tasks/image,tasks/guest,scripts/guest-kernel,images,packaging}
cp tasks/image/build "$repo/tasks/image/build"
cp scripts/_lib.sh scripts/image-dir.sh "$repo/scripts/"
cp images/packages.env "$repo/images/"
cp packaging/*.md packaging/*.txt "$repo/packaging/"
printf source >"$work/source"
printf 'GUEST_LINUX_SHA256=%s\n' "$(sha256sum "$work/source" | cut -d ' ' -f1)" \
	>"$repo/scripts/guest-kernel/source-pin.sh"
cat >"$work/bin/uname" <<'SH'
#!/usr/bin/env bash
case "$1" in
-m) echo aarch64 ;;
-s) echo Linux ;;
esac
SH
cat >"$work/bin/go" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" == build && "$2" == -o ]]
printf '#!/usr/bin/env bash\nexit 0\n' >"$3"
chmod +x "$3"
SH
cat >"$work/bin/mise" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1 $2 $3" == 'run guest-kernel:build arm64' ]]
mkdir -p "$4"
printf 'producer checksum: OK\n'
printf kernel >"$4/kernel"
printf config >"$4/kernel.config"
printf '6.18.65\n' >"$4/kernel.release"
printf source >"$4/linux.tar.xz"
SH
cat >"$repo/tasks/guest/build" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$4/linux-$2"
printf cpio >"$4/linux-$2/initramfs.cpio"
SH
cat >"$work/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1 $2" != 'buildx inspect' ]] || exit 0
[[ "$1 $2" == 'buildx build' ]]
for arg in "$@"; do
	case "$arg" in
	type=local,dest=*) out=${arg#type=local,dest=} ;;
	esac
done
mkdir "$out"
for file in kernel initramfs.cpio root.ext4 packages.tsv; do
	printf fixture >"$out/$file"
done
SH
chmod +x "$work/bin/"* "$repo/tasks/guest/build"
result=$(XDG_CACHE_HOME="$work/cold-cache" bash "$repo/tasks/image/build" --arch arm64 2>"$work/producer.log")
[[ "$result" == "$work/cold-cache/sbxr/deps/image/dev/linux-arm64" ]] || {
	printf 'FAIL captured producer progress as image path: %s\n' "$result" >&2
	exit 1
}
grep -q 'producer checksum: OK' "$work/producer.log"
echo 'PASS cold producer progress goes to stderr; stdout is only the image directory'
