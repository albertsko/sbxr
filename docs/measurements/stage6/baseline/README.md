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
