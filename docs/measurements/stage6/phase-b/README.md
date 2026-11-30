# Phase B trial queue

**No removals are approved.** [Proposals](trials.yaml) name one action per trial. The [offline inventory](inventory-arm64.json) describes a cached arm64 guest, not the G1 baseline or a booted guest. It records installed packages with dependency expressions (including alternatives), not build-time packages. The `tools` stage in [`images/Dockerfile`](../../../../images/Dockerfile) is not a reason to strip anything from the guest.

## Reproduce the inventory

Set `IMAGE` to an existing image output directory. The command checks the root, manifest and package inventory against the image's `SHA256SUMS`. Compare those digests with the coordinator's measured parent before reusing the inventory. On macOS, point `DEBUGFS` at Homebrew's e2fsprogs `sbin/debugfs`. Capture under the shared VM lock, outside physical measurement windows:

```sh
TZ=UTC uv run --script tasks/image/phase-b-inventory "$IMAGE" > inventory.json
```

The two proposals remove **no packages**. The package dependency closure stays installed. Do not extrapolate a file's logical size to compressed savings. No package removal is proposed without a solver transaction listing all affected packages.

For the inventoried disk (`bed521a12e7a69927c6d8b8b44ca708291820479146b032f82e97375be61e908`), the logical length was 1,457,520,640 bytes. Apple gzip 487.40.2 (`/usr/bin/gzip -n -9 -c`, with pipeline failure propagation) emitted 429,758,827 bytes under the shared lock. This is not an archive size, a G1 receipt or evidence of a reduction.

The image contains static enablement links for the apt timers and `fstrim.timer`, but not `man-db.timer` in `timers.target.wants`. This says nothing about runtime activation or service memory. Collect `systemctl list-timers --all`, running services, and the boot critical chain from the real parent before proposing a timer experiment. Do not mask trim without checking sparse-space return. Existing getty masks are not new savings.

Do not remove locales without identifying supported diagnostic output, or modules without showing that the guest, Docker, networking, AppArmor, filesystems and foreign-architecture workflows do not require them. Leave required utilities, licenses and troubleshooting tools in place.

## After the coordinator opens G1

1. Freeze the passing unstripped parent and A1 receipt. Repeat the inventory for the exact parent on each architecture. Record the content key, checksums, release/harness commits, config, host, tool versions and guest resources. Run one proposed action per trial with identical pins.
2. Build only outside measurement windows. Use the shared `sbxr-image-gc1` builder for both architectures. Run `BUILDX_BUILDER=sbxr-image-gc1 mise run image:check-repro --arch "$arch"` for each of `arm64` and `amd64`. Do not boot Linux arm64 in Stage 6.
3. For parent and trial, use the same compressor binary and version. With `set -o pipefail`, count `gzip -n -9 -c "$IMAGE/root.ext4" | wc -c` separately from root logical length and actual release archive size. Record signed delta as trial minus parent. Do not attribute archive compression differences to memory.
4. Under the VM lock, run matched H2 samples with distinct fresh-data and persistent-data cases. Record raw timing vectors, paired growth, medians, ranges, strict hard-limit results and relevant dependency checks. Use an unchanged control if variation overlaps.
5. Before promotion, run the full Docker, security and lifecycle suite, including populated-data root upgrade with modified and deleted `/etc` entries. Compare the final combined image with the original unstripped parent. Attach immutable logs and receipts per architecture to the completed H5 records. Reject regressions, mark noise inconclusive and distinguish compressed-size-only improvements.

See [decision 0009, H1-H5](../../../decisions/0009-stage6-contracts.md) for acceptance criteria.
