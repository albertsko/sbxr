#!/usr/bin/env bash
set -euo pipefail

# Run inside the Ubuntu image so modules and userspace match the bundled guest kernel.
tree="$(mktemp -d)"
trap 'rm -rf -- "$tree"' EXIT
mkdir -p "$tree"/{dev,etc,proc,run,sbin,sys,tmp,var}
ln -s ../run "$tree/var/run"
install -m755 /usr/local/libexec/sbxr-workload "$tree/init"
install -m755 "$(command -v crun)" "$tree/sbin/crun"
install -m755 "$(command -v kmod)" "$tree/sbin/modprobe"
for tool in "$tree/sbin/crun" "$tree/sbin/modprobe"; do
	ldd "$tool" | awk '{for (i=1;i<=NF;i++) if ($i ~ /^\//) print $i}' | while read -r library; do
		cp -L --parents "$library" "$tree"
	done
done

modules=(/lib/modules/*)
[[ ${#modules[@]} == 1 ]]
version="${modules[0]##*/}"
for module in vmw_vsock_virtio_transport tun binfmt_misc virtiofs; do
	modprobe --set-version "$version" --show-depends "$module" | awk '$1 == "insmod" {print $2}' | while read -r path; do
		cp -L --parents "$path" "$tree"
	done
done
mkdir -p "$tree/lib/modules/$version"
cp -L "/lib/modules/$version"/modules.{dep.bin,alias.bin,builtin.bin,softdep} "$tree/lib/modules/$version/"
case "$(uname -m)" in
aarch64) foreign=x86_64 ;;
x86_64) foreign=aarch64 ;;
*) exit 1 ;;
esac
mkdir -p "$tree/usr/bin"
cp "/usr/bin/qemu-$foreign" "$tree/usr/bin/"
cp "/usr/lib/binfmt.d/qemu-$foreign.conf" "$tree/sbin/emulation.conf"
mkdir -p /out
(cd "$tree" && find . -print0 | cpio --null --quiet -o -H newc | gzip -1) >/out/workload.initrd
