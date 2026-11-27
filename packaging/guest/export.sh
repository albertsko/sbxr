#!/usr/bin/env bash
set -euo pipefail

mkdir -p /out
mv /guest/out/workload.initrd /out/
rmdir /guest/out
cp /guest/boot/vmlinuz-* /out/vmlinuz
# Boot directly when the Ubuntu kernel includes its block transport and root filesystem.
if grep -qx CONFIG_VIRTIO_BLK=y /guest/boot/config-* && grep -qx CONFIG_EXT4_FS=y /guest/boot/config-* && grep -qx CONFIG_VIRTIO_MMIO=y /guest/boot/config-*; then
	: >/out/initrd
else
	cp /guest/boot/initrd.img-* /out/initrd
fi
truncate -s 8G /out/root.raw
rm -f /guest/etc/resolv.conf
printf "nameserver 192.168.127.1\n" >/guest/etc/resolv.conf
mke2fs -q -t ext4 -F -L cloudimg-rootfs -d /guest /out/root.raw
mkdir -p /data/docker /data/containerd
truncate -s 16G /out/data.raw
mke2fs -q -t ext4 -F -L sbxr-data -d /data /out/data.raw
