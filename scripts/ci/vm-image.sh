#!/usr/bin/env bash
set -euo pipefail
arch=${1:?architecture required}
if [[ "${SBXR_VM_PREPARED:-0}" != 1 ]]; then
	exec timeout 60m mise run image:build --arch "$arch"
fi
image_dir=$(bash scripts/image-dir.sh "$arch")
[[ -f "$image_dir/SHA256SUMS" ]] || {
	echo "prepared VM image is missing: $image_dir" >&2
	exit 1
}
for file in kernel initramfs.cpio root.ext4 manifest.json packages.tsv kernel-NOTICE.txt THIRD-PARTY.md; do
	grep -Eq "^[a-f0-9]{64}  (\\./)?${file//./\\.}$" "$image_dir/SHA256SUMS" || {
		echo "prepared VM image checksum missing: $file" >&2
		exit 1
	}
done
(cd "$image_dir" && sha256sum -c SHA256SUMS) >&2
printf '%s\n' "$image_dir"
