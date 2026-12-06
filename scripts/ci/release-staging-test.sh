#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/tasks/deps" "$tmp/library"
cp tasks/deps/prepare-release "$tmp/tasks/deps/"
cat >"$tmp/tasks/keychain-helper" <<'SH'
#!/usr/bin/env bash
printf helper >"$1"
SH
chmod +x "$tmp/tasks/keychain-helper"
for target in darwin-arm64 linux-amd64 linux-arm64; do
	dir="$tmp/payloads/library-$target"
	mkdir -p "$dir"
	lib=libkrun.so.1
	[[ $target != darwin-arm64 ]] || lib=libkrun.1.dylib
	printf library >"$tmp/library/$lib"
	printf 'Apache License' >"$tmp/library/LICENSE"
	printf header >"$tmp/library/libkrun.h"
	tar -czf "$dir/fixture.tar.gz" -C "$tmp/library" "$lib" LICENSE libkrun.h
	(cd "$dir" && shasum -a 256 fixture.tar.gz >SHA256SUMS)
	image="$tmp/payloads/linux-${target##*-}"
	mkdir -p "$image"
	printf cpio >"$image/initramfs.cpio"
	printf notices >"$image/THIRD-PARTY.md"
	printf forbidden >"$image/root.ext4"
done
bash "$tmp/tasks/deps/prepare-release"
for target in darwin-arm64 linux-amd64 linux-arm64; do
	dest="$tmp/bin/release-payloads/$target/libexec/sbxr"
	[[ -s $dest/initramfs.cpio && -s $dest/libkrun-LICENSE.txt && -s $dest/THIRD-PARTY.md ]]
	[[ ! -e $dest/root.ext4 ]]
done
if bash "$tmp/tasks/deps/prepare-release"; then
	echo 'FAIL: reused release staging'
	exit 1
fi
echo 'release-staging-test: PASS'
