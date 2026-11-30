#!/usr/bin/env bash
set -euo pipefail
umask 022

arch=$1 release=$2 image=$3
mkdir /build/package
cd /build/package
install -m 644 "$image" kernel
install -m 644 /build/.config kernel.config
install -m 644 /build/{System.map,modules.builtin,modules.builtin.modinfo} /src/COPYING .
{
	printf 'Linux %s, built for sbxr (%s).\nCorresponding source: sbxr-kernel-v%s-source.tar.gz\n\n' "$KERNEL_VERSION" "$release" "$release"
	cat /src/LICENSES/preferred/GPL-2.0 /src/LICENSES/exceptions/Linux-syscall-note
} >NOTICE
python3 /work/scripts/guest-kernel/manifest.py "$arch" "$release" >manifest.json
archive="/out/sbxr-kernel-v$release-linux-$arch.tar.gz"
tar --format=ustar --numeric-owner --owner=0 --group=0 --mode=0644 --mtime="@$KERNEL_EPOCH" \
	-cf - COPYING NOTICE System.map kernel kernel.config manifest.json modules.builtin modules.builtin.modinfo |
	gzip -n -9 >"$archive.tmp"
mv "$archive.tmp" "$archive"
