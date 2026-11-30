# Stage 6: size-only trials

## S6-STRIP-001: QEMU payload selection (reverted)

Rejected by contract before qualification. [Decision 0009, K8](../../../decisions/0009-stage6-contracts.md) requires every static emulator and `F` registration to remain unchanged. [Product requirement 8](../../../../PROMPT.md) treats amd64 on Apple Silicon as an example, not a limit. No accepted size delta. No QEMU filter remains in the build.

## Parent inventory

The unstripped parent is `721b5a4`, kernel `6.18.65-sbxr.1`. The [package inventory](parent-packages-arm64.tsv) comes from the built guest. Its QEMU packages are `1:10.2.1+ds-1ubuntu3.3`. Static inspection found 33 QEMU executable files, seven CLI aliases, 33 registration sources and 31 registration links in the arm64 root. The `qemu-user` installed-size entry alone was 166,279 KiB, larger than any other guest package. The next largest packages are the required Docker engine, containerd, Buildx, Docker CLI and Compose. Do not strip those.

## Measurement

For each `mise run image:build --arch arm64` output, run:

```bash
set -euo pipefail
cd "$image_dir"
stat -f %z root.ext4
/usr/bin/gzip -V
/usr/bin/gzip -n -9 -c root.ext4 | wc -c
```

Use the same Apple gzip 487.40.2 for both disks. The compressed stream contains `root.ext4` only, not the kernel, the initramfs, or the release archive. The parent disk had content key `9cd2fa836ce1789ef218c7c5de50143b`, SHA-256 `982fcd9fa6786fe8d2d9869141251d62a78f2e7344c8b0c8796a4e9efe82da66`, manifest SHA-256 `158ca2033c6d353fb77666f1512f926e27e2bfd8301ee60781b39e40d5f11564`, logical length 1,060,110,336 bytes, and compressed length 226,095,448 bytes.

No archive-size, memory or boot-time improvement is claimed.
