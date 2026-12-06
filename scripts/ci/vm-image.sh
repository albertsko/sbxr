#!/usr/bin/env bash
set -euo pipefail
arch=${1:?architecture required}
if [[ "${SBXR_VM_PREPARED:-0}" != 1 ]]; then
	exec timeout 60m mise run image:build --arch "$arch"
fi
image_dir=$(mise run image:build --arch "$arch" --print-dir)
[[ -f "$image_dir/SHA256SUMS" ]] || {
	echo "prepared VM image is missing: $image_dir" >&2
	exit 1
}
(cd "$image_dir" && sha256sum -c SHA256SUMS) >&2
printf '%s\n' "$image_dir"
