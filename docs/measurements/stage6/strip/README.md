# Stage 6: size-only trials

## S6-STRIP-001: QEMU payload selection (reverted)

Rejected by contract before qualification. [Decision 0009, K8](../../../decisions/0009-stage6-contracts.md) requires every static emulator and `F` registration to remain unchanged. [Product requirement 8](../../../../PROMPT.md) treats amd64 on Apple Silicon as an example, not a limit. No accepted size delta. No QEMU filter remains in the build.

The rejected arm64 disk (`1ee83dc162e5af51922c41f94c009863487f9cda8696e07b5c9159d8790a4e37`) compressed to 171,856,630 bytes, a delta of -54,238,818 bytes. It retained only one registration. The size reduction does not justify that functional regression.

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

## S6-STRIP-002: source-backed Python bytecode (kept)

Rebuilt from the **unstripped** parent, not from trial 001. Remove only derived `.pyc` files from `/usr/lib/python*/**/__pycache__` when their corresponding `.py` files are regular, non-symlink files. Source-only import is supported even when Python cannot write a replacement cache on the read-only root. Preserve bytecode-only modules and bytecode whose source is a symlink. No package or service changes.

The arm64 trial's disk is 1,044,381,696 bytes logical, 221,410,279 bytes compressed. Against the original parent, that is **-4,685,169 compressed bytes** (-15,728,640 logical bytes). Content key: `1220635c6afcc760a1ef1723b34a2426`. Root SHA-256: `12eab178440cdabc1d338c564b85e4981c1fde23d2a61b0f1feb37f704a93dfa`. Manifest SHA-256: `b1c47900bc075c945ccac0a2adfaa3b8c1900b9ec50bf417854f3cacf2844369`. Package inventory, kernel, initramfs, builtin metadata and kernel notice SHA-256 values match the parent.

The [offline comparison](check-pyc.py) traverses both unmounted disks with `debugfs`. It verified identical paths, types, modes, owners, groups and file lengths except for the [622 removed caches](source-backed-pyc-arm64.txt) totalling 12,217,997 bytes. Every removed cache has a regular source in the trial. This checks metadata, not file contents.

```bash
DEBUGFS=/opt/homebrew/opt/e2fsprogs/sbin/debugfs uv run --script check-pyc.py \
  "$parent/root.ext4" "$trial/root.ext4" > removed.txt
diff -u source-backed-pyc-arm64.txt removed.txt
```

### Qualification

On Apple Silicon, the following commands passed in order with umask `022`, a private Docker configuration with `cliPluginsExtraDirs`, the `sbxr-image-gc1` Lima builder and `mac-vm-slot.sh`:

1. `mise run image:check-repro --arch arm64`: two no-cache builds matched every checksum, including the measured candidate's `root.ext4`.
2. `SBXR_VM_TEST_RUN='^TestKernelAcceptance$' mise run test:vm`: `TestKernelAcceptance` passed (7.72 s).
3. `mise run test:vm`: all five VM test packages passed, including a second `TestKernelAcceptance` (7.24 s).
4. `mise run test:e2e`: `TestE2E` passed (813.42 s) and the remaining packages passed.
5. `mise run ci`: passed.

Stop here. The next documentation candidate is much smaller (2.55 MB logical across all documentation, including required notices). The apt lists, man pages and translation trees examined contain no regular payload worth a separate trial. Leave the debconf database and all redistribution notices alone. Linux runtime and memory qualification were outside this size-only trial.
