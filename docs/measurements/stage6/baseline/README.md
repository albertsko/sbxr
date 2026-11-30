# Phase A physical memory

The original unstripped image exceeded 512 MiB on a **busy host**. Other lanes were active on this Mac. This is diagnostic evidence, not a G1 verdict. G1 is pending a coordinator-confirmed quiet window. Do not start stripping, add masks, or change the default capacity on the strength of this run.

## Original run

The [receipt](original/receipt.json) identifies the commit and image. [Raw counters and timings](original/stage5-measurements.json) cover three pairs. All pairs used two CPUs and 2048 MiB. The workers were absent before each wake. The harness waited for five seconds of unchanged passive countdown deadline and confirmed a worker remained at the on sample. The spawn timestamp is the host filesystem timestamp of the PID append immediately following `command.Start()` in the tagged daemon.

| Pair | Store              | Physical growth (MiB) | Spawn to info (s) |
| ---- | ------------------ | --------------------: | ----------------: |
| 1    | Newly created host |                1098.1 |              7.27 |
| 2    | Persistent         |                 940.9 |              2.66 |
| 3    | Persistent         |                1109.8 |              2.66 |

Median: 1098.1 MiB. Range: 169.0 MiB. The 384 MiB target and strict 512 MiB limit both failed. These are host-wide physical differences, not process footprints. Compare deltas, not absolute host totals. The free guest capacity and DAX window do not explain the result: capacity is a boot setting and this VM has no DAX share.

## Diagnostic recipes (busy host)

Run each through the shared physical VM lock. Use `mise run measure:diagnose -- <recipe>` for diagnostic runs and `mise run test:measure` for the separate default-capacity gate. The tasks create a unique evidence directory for each invocation. Set `SBXR_MEASURE_HOST_CONDITION` to the coordinator-confirmed host condition for the receipt.

- `store`: pull the pinned BusyBox image, build the suite's scratch image and measure three off/on pairs using the populated store.
- `reclaim`: write and unlink 64 MiB of guest tmpfs pages, sample the physical metric before and after, and again after 10 and 60 seconds. Then inspect the virtio bus, memory counters, cgroup peaks and process `smaps_rollup`. Guest shells perturb the result. Cgroup peaks are lifetime maxima, not isolated command peaks. Do not add PSS, cache and cgroup usage together. A bound driver or negotiated feature alone does not prove host page return.
- `1536`, then `1024`: change only the temporary host config and check the effective capacity in the worker config. A passing memory experiment still needs both BuildKit drivers, concurrent builds, Compose, Testcontainers, foreign-architecture and privileged workloads, shutdown, and guest pressure/OOM checks before proposing a new default.

Do not use cache drops, zram, or a different physical memory metric to produce a passing result.

The first [store experiment](busy-host/store/stage5-measurements.json) measured 852.8 MiB median (184.8 MiB range). A busy host and unmatched controls prevent attributing the difference to store state. The first [reclaim](busy-host/reclaim/test.log) attempt failed before touching guest memory because it lacked a PTY. Both capacity checks ([1536](busy-host/1536/test.log), [1024](busy-host/1024/test.log)) detected the original 2048 MiB capacity rather than the requested override. Those samples provide no capacity comparison. The corrected recipes allocate a PTY and create the temporary host after writing the override.

## Corrected busy-host diagnostics

The [1536 MiB run](busy-host/v2-1536/stage5-measurements.json) measured 811.0 MiB median growth (47.1 MiB range), and the [1024 MiB run](busy-host/v2-1024/stage5-measurements.json) measured 824.8 MiB (103.9 MiB range). Neither reached 512 MiB. The difference between them is smaller than either run's range. There is no evidence for choosing a smaller default or testing 768 or 512 MiB.

The [reclaim transcript](busy-host/v2-reclaim/test.log.gz) reports `CONFIG_PAGE_REPORTING=y`, the bound `virtio_balloon` driver and negotiated feature bit 5 (`VIRTIO_BALLOON_F_REPORTING`). Relative to the pre-touch host sample, physical usage was +36.0 MiB after touching 64 MiB, +36.0 immediately after unlink, +49.7 at 10 seconds and -89.6 at 60 seconds. The last change exceeds the entire touched allocation. Do not interpret that change as bytes returned by balloon replacement. The host was busy and the pinned VMM exports no per-run replacement counters here.

After the touch/free pass the guest reported 1,697,492 KiB available, 401,632 KiB cached, 84 KiB dirty, 0 KiB in writeback, 104,972 KiB anonymous, 49,744 KiB slab, 2,560 KiB page tables and 1,904 KiB kernel stacks. `dockerd` and `containerd` had 112,670 and 55,381 KiB PSS, respectively. This is booted guest demand, not host savings. Embedded BuildKit shares `dockerd`. A container BuildKit instance and short-lived command peaks were not isolated. These numbers support investigating clean cache and free-page replacement, not removing a security or idle observer.

The same frozen root measured 429,758,827 bytes with [the specified gzip settings](original/root.ext4.gzip-9.bytes), compared with [1,457,520,640 logical bytes](original/root.ext4.logical.bytes). Use the level-9 count for Phase B comparisons, not the earlier level-6 count.
