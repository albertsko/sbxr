# Stage 6 macOS arm64 quiet gate

[Window timestamps and exit statuses](window.log) cover one exclusive lock on 2026-11-30. All measurements used production libkrun `1.19.8-sbxr.5`. No diagnostic dylib was substituted.

- `g1/`: `SBXR_MEASURE_HOST_CONDITION=quiet mise run test:measure` at `ef18259`, before the limit changed. The [JSON](g1/stage5-measurements.json) includes all three pairs and raw system counters. Only this run determines the new limit.
- `latency/`: independent `idle-latency` recipe at the same commit. The [test log](latency/test.log.gz) records the cold and warm operations separately.
- `k10-old/`, `k10-new/`: the unmodified paired test ran first with the explicitly staged Ubuntu image from `mise run deps` at `d9dcbc3`, then with the candidate image at `ef18259`. Both runs used the same signed e2e binary, helper and libkrun. Each started with fresh data, then measured two persisted boots. The Ubuntu archive decoded to the same raw kernel as the staged image. `kernel.json` in each directory records the input archive and payload sizes and hashes.

The [comparison](k10-compare.log) passes with the documented Ubuntu kernel packages and dependencies excluded. All remaining package rows match. Do not treat the old/new medians (628.0/494.1 MiB, ranges 50.5/173.3 MiB) as a kernel-only effect. The old run completed all samples but failed the old 512 MiB limit. The candidate passed. For the accepted limit and latency observations, see [decision 0009](../../../decisions/0009-stage6-contracts.md#quiet-macos-arm64-gate-at-ef18259-2026-11-30).
