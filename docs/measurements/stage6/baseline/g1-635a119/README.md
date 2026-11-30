# Unstripped G1 result: failed

The production-libkrun run at `635a119` started at 08:57:19 UTC and ended at 08:58:03 UTC on 2026-11-30. Median physical growth was 913.3 MiB (pair order: 913.3, 863.8, 924.1 MiB). Neither the strict 512 MiB limit nor the 384 MiB target passed. No retry or sample exclusion.

The original receipt records the requested condition `quiet`. The coordinator subsequently reported possible compilation by another lane at startup and paused it. Quiet conditions across the entire run are not verified. Keep this qualification with the original receipt. No diagnostic library, cache eviction or instrumentation was enabled in acceptance.
