# Streaming the arm64 raw kernel

Booting the same image with a 1 MiB kernel buffer removed **69.38 MiB of dirty `Malloc Large` regions** at idle in each comparison. The worker's total idle footprint fell by 33.03 and 53.48 MiB. Host growth fell in both pairs, but by very different amounts. Neither patched run was below 512 MiB. This diagnostic does not replace the [G1 acceptance run](../baseline/g1-635a119/README.md).

## Results

Sizes are MiB (1,048,576 bytes). Each row links to the exact checkpoint counters, peak, malloc region categories, dylib digest and receipt.

| Run, in order           | Dirty malloc large (regions) | Worker peak | Worker idle | Host off-to-idle growth |
| ----------------------- | ---------------------------: | ----------: | ----------: | ----------------------: |
| [Control 1](control-1/) |                    71.69 (2) |     1297.80 |     1291.81 |                  970.12 |
| [Patched 1](patched-1/) |                     2.31 (1) |     1258.78 |     1258.78 |                  784.28 |
| [Control 2](control-2/) |                    71.69 (2) |     1276.92 |     1276.92 |                  847.89 |
| [Patched 2](patched-2/) |                     2.31 (1) |     1223.44 |     1223.44 |                  815.69 |

One large region disappeared. `vmmap` classified the control regions as empty but resident and dirty. Region bytes are not additional to the worker footprint. The lifetime peak comes from `footprint`'s `phys_footprint_peak`, not its rounded `vmmap` equivalent. Idle footprint is `proc_pid_rusage().phys_footprint`. Host growth is the difference between two host-wide physical counters. Two pairs cannot separate the loader's contribution to host growth from host and guest variation.

## Reproduce

Use harness commit `030d392`, the production `sbxr.1` dylib, and a private build of pinned libkrun `c4d283c` with [patch 0001](../../../../patches/libkrun/0001-disable-implicit-libkrunfw-lookup.patch) and [patch 0002](../../../../patches/libkrun/0002-stream-arm64-raw-kernel.patch). `scripts/libkrun/build.sh` applies both patches and invokes `check.sh`. The Darwin build passed the exports, deployment target, signature, dependencies and firmware lookup checks. The canary also loaded in the positive control.

Hold `mac-vm-lock.sh` across the batch. Set `SBXR_MEASURE_DYLIB` to the absolute dylib path for each arm and run `mise run measure:diagnose kernel-stream`. Each run stopped the initialized host, sampled physical memory, woke it with Docker info and sampled the worker and host after the passive idle check. All four used image key `3c663154d11806da70b43a9ad8f9764f`, with no guest intervention or reclaim tracing. The coordinator reserved the host for heavy work. Light editing by other lanes was allowed.

Batch: 2026-11-30 10:23:58 to 10:31:14 UTC, including receipt generation. Individual sample windows are recorded in the receipts.
