#!/usr/bin/env bash
# Read in a disposable sbxr guest via host shell, never during acceptance.
set -euo pipefail

uname -sr
if [[ -r /proc/config.gz ]]; then
	zgrep '^CONFIG_PAGE_REPORTING=' /proc/config.gz
else
	grep '^CONFIG_PAGE_REPORTING=' "/boot/config-$(uname -r)"
fi
for device in /sys/bus/virtio/devices/*; do
	[[ -f "$device/device" ]] || continue
	printf 'virtio %s id=%s driver=%s features=%s\n' "$device" "$(cat "$device/device")" "$(readlink "$device/driver" || true)" "$(cat "$device/features" || true)"
done
cat /proc/meminfo
grep -E '^(dentry|inode_cache|ext4_inode_cache|buffer_head|kmalloc-)' /proc/slabinfo || true
for stat in /sys/fs/cgroup/system.slice/*/memory.stat; do
	service="${stat%/memory.stat}"
	printf '\ncgroup %s\n' "$service"
	grep -E '^(anon|file|kernel|pagetables|kernel_stack|file_dirty|slab) ' "$stat"
	cat "$service/memory.peak"
done
for process in /proc/[0-9]*; do
	[[ -r "$process/smaps_rollup" ]] || continue
	name="$(cat "$process/comm" 2>/dev/null)" || continue
	printf 'process %s %s ' "${process##*/}" "$name"
	awk '/^(Pss|Private_Dirty):/{printf "%s %s KiB ", $1,$2} END{print ""}' "$process/smaps_rollup" 2>/dev/null || true
done
