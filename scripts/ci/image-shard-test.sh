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
cp tasks/deps/libkrun/{build,_lib.sh} "$repo/tasks/deps/libkrun/"
mkdir -p "$repo/scripts/libkrun" "$repo/patches" "$repo/tasks/libkrun" "$repo/internal/host"
cp -R scripts/libkrun/. "$repo/scripts/libkrun/"
cp -R patches/libkrun "$repo/patches/"
cp -R tasks/libkrun/. "$repo/tasks/libkrun/"
cp -R internal/host/vmm "$repo/internal/host/"
cp mise.toml go.mod go.sum "$repo/"
cat >"$repo/tasks/image/build" <<'SH'
#!/usr/bin/env bash
echo 'FAIL: shard invoked image build' >&2
exit 42
SH
printf '#!/usr/bin/env bash\nexit 0\n' >"$repo/tasks/test-e2e"
cat >"$work/bin/mise" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
'install --dry-run-code') ;;
'run deps') bash tasks/deps/_default ;;
'run build') bash tasks/deps/_default; bash tasks/build ;;
'run test:vm' | 'run test:e2e')
	bash tasks/deps/libkrun/build
	cmp libexec/sbxr/root.ext4 "$PREPARED/root.ext4"
	printf '%s\n' "$*" >>"$SHARD_TEST_RUNS"
	;;
'run test:e2e:images') ;;
'run libkrun:build')
	perl -e 'exit(mkdir($ARGV[0]) ? 0 : 1)' "$SHARD_TEMP/producer-active"
	trap 'rmdir "$SHARD_TEMP/producer-active"' EXIT
	printf build >>"$SHARD_TEMP/producer-calls"
	sleep 1
	source scripts/libkrun/inputs.sh
	target=$SHARD_NATIVE_TARGET
	lib=libkrun.so.1
	[[ $target != darwin-arm64 ]] || lib=libkrun.1.dylib
	mkdir -p "dist/libkrun/$target" "$SHARD_TEMP/library"
	printf lib >"$SHARD_TEMP/library/$lib"
	printf license >"$SHARD_TEMP/library/LICENSE"
	printf header >"$SHARD_TEMP/library/libkrun.h"
	tar -czf "dist/libkrun/$target/libkrun-v$LIBKRUN_VERSION-$LIBKRUN_REVISION-$target.tar.gz" \
		-C "$SHARD_TEMP/library" "$lib" LICENSE libkrun.h
	;;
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
chmod +x "$work/bin/"* "$repo/tasks/image/build" "$repo/tasks/test-e2e" "$repo/tasks/deps/libkrun/build"
export PATH="$work/bin:$PATH" XDG_CACHE_HOME="$work/cache"
export SHARD_TEMP="$work" SHARD_TEST_RUNS="$work/runs"
export MISE_TRUSTED_CONFIG_PATHS="$repo"
native_arch=$(uname -m)
case "$native_arch" in
arm64 | aarch64) native_arch=arm64 ;;
x86_64) native_arch=amd64 ;;
*) exit 1 ;;
esac
SHARD_NATIVE_TARGET="$(uname -s | tr '[:upper:]' '[:lower:]')-$native_arch"
export SHARD_NATIVE_TARGET
PREPARED=$(bash scripts/image-dir.sh arm64)
export PREPARED
lib="$XDG_CACHE_HOME/sbxr/deps/libkrun/fixture/linux-arm64"
mkdir -p "$PREPARED" "$lib"
mkdir -p "$XDG_CACHE_HOME/sbxr/deps/libkrun/current"
ln -s ../fixture/linux-arm64 "$XDG_CACHE_HOME/sbxr/deps/libkrun/current/linux-arm64"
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
[[ $(cat "$work/producer-calls") == build ]] || {
	echo 'FAIL: shard rebuilt libkrun'
	exit 1
}
# Corruption must rebuild, and simultaneous same-target callers must share that rebuild.
target=$SHARD_NATIVE_TARGET
printf corrupt >"$XDG_CACHE_HOME/sbxr/deps/libkrun/current/$target/LICENSE"
: >"$work/producer-calls"
bash "$repo/tasks/deps/libkrun/build" >"$work/first" &
first=$!
bash "$repo/tasks/deps/libkrun/build" >"$work/second" &
second=$!
result=0
wait "$first" || result=$?
wait "$second" || result=$?
[[ $result == 0 ]]
[[ $(cat "$work/producer-calls") == build ]] || {
	echo 'FAIL: concurrent callers rebuilt libkrun'
	exit 1
}
printf '\n# changed producer input\n' >>"$repo/scripts/libkrun/inputs.sh"
bash "$repo/tasks/deps/libkrun/build" >"$work/changed"
[[ $(cat "$work/producer-calls") == buildbuild ]] || {
	echo 'FAIL: stale producer inputs reused'
	exit 1
}
# Exercise the real key, not a second implementation of its input list.
: >"$work/producer-calls"
cp "$repo/mise.toml" "$work/mise"
sed 's/^perl = .*/perl = "0.0.0"/' "$work/mise" >"$repo/mise.toml"
bash "$repo/tasks/deps/libkrun/build" >"$work/unrelated"
[[ ! -s "$work/producer-calls" ]] || {
	echo 'FAIL: unrelated tool invalidated local reuse'
	exit 1
}
sed 's/^rust = .*/rust = "0.0.0"/' "$work/mise" >"$repo/mise.toml"
bash "$repo/tasks/deps/libkrun/build" >"$work/tool-pin"
[[ $(cat "$work/producer-calls") == build ]] || {
	echo 'FAIL: changed Rust pin reused local output'
	exit 1
}
CFLAGS=-O1 bash "$repo/tasks/deps/libkrun/build" >"$work/flags"
CFLAGS=-O1 bash "$repo/tasks/deps/libkrun/build" >"$work/flags-reused"
[[ $(cat "$work/producer-calls") == buildbuild ]] || {
	echo 'FAIL: compiler flag reuse boundary'
	exit 1
}
cp "$work/mise" "$repo/mise.toml"
: >"$work/producer-calls"
XDG_CACHE_HOME="$work/cache-first" bash "$repo/tasks/deps/libkrun/build" >"$work/first" &
first=$!
XDG_CACHE_HOME="$work/cache-second" bash "$repo/tasks/deps/libkrun/build" >"$work/second" &
second=$!
result=0
wait "$first" || result=$?
wait "$second" || result=$?
[[ $result == 0 ]]
[[ $(cat "$work/producer-calls") == buildbuild ]] || {
	echo 'FAIL: separate caches lost a producer'
	exit 1
}
for cache in cache-first cache-second; do
	XDG_CACHE_HOME="$work/$cache" bash "$repo/tasks/deps/libkrun/build" >"$work/reused"
done
[[ $(cat "$work/producer-calls") == buildbuild ]] || {
	echo 'FAIL: separate cache payload was corrupted'
	exit 1
}
printf 'run test:vm\nrun test:e2e\n' >"$work/want"
diff -u "$work/want" "$SHARD_TEST_RUNS"
echo 'PASS shard entry points reuse prepared images and reject missing/corrupt images without image builds'
