#!/usr/bin/env bash
set -euo pipefail
scripts/guest-kernel/stage.sh "$RUNNER_TEMP/inputs"
scripts/guest-kernel/source.sh "$RUNNER_TEMP/inputs" builds assets
prefix="sbxr-kernel-v$KERNEL_VERSION-$KERNEL_REVISION"
for arch in amd64 arm64; do
	cp "builds/$arch/$prefix-linux-$arch.tar.gz" assets/
	cp "builds/$arch/$prefix-builder-linux-$arch.oci.tar" assets/
done
cd assets
sha256sum -- *.tar.gz *.oci.tar >SHA256SUMS
echo "tag=guest-kernel-v$KERNEL_VERSION-$KERNEL_REVISION" >>"$GITHUB_OUTPUT"
