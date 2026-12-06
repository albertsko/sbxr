#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
repo="$work/repo"
mkdir -p "$repo"/{scripts/ci,tasks/deps/libkrun,tasks/image} "$work/bin"
cp scripts/ci/{vm,e2e,vm-image}.sh "$repo/scripts/ci/"
cp scripts/{_lib,image-dir}.sh "$repo/scripts/"
cp tasks/deps/_default "$repo/tasks/deps/"
cp tasks/build "$repo/tasks/"
cat >"$repo/tasks/image/build" <<'SH'
#!/usr/bin/env bash
echo 'FAIL: shard invoked image build' >&2
exit 42
SH
printf '#!/usr/bin/env bash\nexit 0\n' >"$repo/tasks/deps/libkrun/download"
cp "$repo/tasks/deps/libkrun/download" "$repo/tasks/test-e2e"
cat >"$work/bin/mise" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
'install --dry-run-code') ;;
'run deps') bash tasks/deps/_default ;;
'run build') bash tasks/deps/_default; bash tasks/build ;;
'run test:vm' | 'run test:e2e')
	cmp libexec/sbxr/root.ext4 "$PREPARED/root.ext4"
	printf '%s\n' "$*" >>"$SHARD_TEST_RUNS"
	;;
'run test:e2e:images') ;;
*) echo "unexpected mise: $*" >&2; exit 1 ;;
esac
SH
cat >"$work/bin/go" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
'env GOOS') echo linux ;;
'env GOARCH') echo arm64 ;;
'list -m') echo example.test/sbxr ;;
'build '*'-o bin/sbxr ./cmd/sbxr') printf host >bin/sbxr ;;
*) echo "unexpected go: $*" >&2; exit 1 ;;
esac
SH
cat >"$work/bin/sudo" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
sysctl | chown) ;;
mktemp) mktemp "$SHARD_TEMP/root.XXXXXX" ;;
rm) rm -f -- "$3" ;;
*) exit 1 ;;
esac
SH
chmod +x "$work/bin/"* "$repo/tasks/image/build" "$repo/tasks/test-e2e" "$repo/tasks/deps/libkrun/download"
export PATH="$work/bin:$PATH" XDG_CACHE_HOME="$work/cache"
export SHARD_TEMP="$work" SHARD_TEST_RUNS="$work/runs"
PREPARED=$(bash scripts/image-dir.sh arm64)
export PREPARED
lib="$XDG_CACHE_HOME/sbxr/deps/libkrun/current/linux-arm64"
mkdir -p "$PREPARED" "$lib"
printf lib >"$lib/libkrun.so.1"
printf license >"$lib/LICENSE"
for file in kernel initramfs.cpio root.ext4 manifest.json packages.tsv kernel-NOTICE.txt THIRD-PARTY.md; do
	printf 'prepared %s\n' "$file" >"$PREPARED/$file"
done
(cd "$PREPARED" && sha256sum ./* >SHA256SUMS)
cp "$PREPARED/root.ext4" "$work/root"
for entry in vm e2e; do
	SBXR_VM_PREPARED=$(awk -v job="$entry" '
		/^  [a-zA-Z0-9_-]+:/ { consumer = ($0 == "  " job ":"); env = 0 }
		/^    [a-zA-Z0-9_-]+:/ { env = ($0 == "    env:") }
		consumer && env && /^      SBXR_VM_PREPARED:/ {
			value = $2; gsub(/"/, "", value); print value
		}
	' ".github/workflows/$entry.yml")
	[[ "$SBXR_VM_PREPARED" == 1 ]] || {
		echo "FAIL: $entry consumer workflow does not enable prepared images" >&2
		exit 1
	}
	export SBXR_VM_PREPARED
	bash "$repo/scripts/ci/$entry.sh"
	cmp "$work/root" "$PREPARED/root.ext4"
	printf corrupt >"$PREPARED/root.ext4"
	if bash "$repo/scripts/ci/$entry.sh" >"$work/out" 2>"$work/error"; then
		echo "FAIL: $entry accepted corrupt image" >&2
		exit 1
	fi
	grep -q 'FAILED' "$work/error"
	cp "$work/root" "$PREPARED/root.ext4"
	mv "$PREPARED/SHA256SUMS" "$work/checksums"
	if bash "$repo/scripts/ci/$entry.sh" >"$work/out" 2>"$work/error"; then
		echo "FAIL: $entry accepted missing image inventory" >&2
		exit 1
	fi
	grep -q 'prepared VM image is missing' "$work/error"
	mv "$work/checksums" "$PREPARED/SHA256SUMS"
done
printf 'run test:vm\nrun test:e2e\n' >"$work/want"
diff -u "$work/want" "$SHARD_TEST_RUNS"
echo 'PASS shard entry points reuse prepared images and reject missing/corrupt images without image builds'
