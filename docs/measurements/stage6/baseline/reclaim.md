# Darwin free-page reporting diagnostics

The unstripped, pinned guest negotiated free-page reporting. A diagnostic build of pinned libkrun `c4d283c233bc0ae1993c289ec2a1b4da2242f1f8` confirmed that the VMM also replaced aligned blocks. This is not a G1 acceptance run.

## Measurements

The [five diagnostic runs](reclaim-comparisons.json) used a busy physical host. The control ran the same guest shell and cache reads as the intervention but did not evict pages. The intervention wrote `1` to `/proc/sys/vm/drop_caches` after working `docker info` and at the first observed idle checkpoint. This tests clean page-cache eviction only. It does not flush dirty data or install a periodic policy.

| Run order | Intervention                             | Second-idle host growth (MiB) | Second-idle worker footprint (MiB) | Replaced / aligned 2 MiB blocks | Fallback (MiB) |
| --------- | ---------------------------------------- | ----------------------------: | ---------------------------------: | ------------------------------: | -------------: |
| 1         | Control                                  |                         481.8 |                       Not recorded |                     1042 / 1042 |              0 |
| 2         | Evict                                    |                         738.3 |                       Not recorded |                     1007 / 1007 |              0 |
| 3         | Evict                                    |                         736.4 |                             1104.8 |                     1033 / 1033 |              0 |
| 4         | Control                                  |                         867.4 |                             1293.1 |                     1042 / 1042 |              0 |
| 5         | Evict, reporting order 8 after readiness |                         721.7 |                             1096.0 |                     1014 / 1014 |             31 |

Host growth is VM-on minus VM-off. Worker footprint is Darwin's `ri_phys_footprint` and is explanatory, not acceptance data. Reporting counters are cumulative from worker start. They count repeated reports and can exceed guest capacity. Replacing a block that was already nonresident need not lower physical use.

The second pair had similar host growth at readiness, before intervention (646.9 and 650.4 MiB). Eviction reduced the second-idle worker footprint by 188.3 MiB and host growth by 131.0 MiB relative to that control. The first pair did not confirm a host reduction and already differed by 394.6 MiB at readiness. Neither result supports an acceptance claim. Order 8 produced fallback calls on sub-block reports without a demonstrated gain beyond run-to-run variation. No cache policy, reporting order, capacity default or libkrun pin has changed.

## Reproduction

Use an isolated checkout of the pinned libkrun commit. Apply [the diagnostic patch](reclaim-darwin.patch) and commit locally in that checkout. Build with `scripts/libkrun/build.sh --src CHECKOUT --out PRIVATE_OUTPUT` under mise with a private `LIBKRUN_WORK`. Do not install the diagnostic library in the shared cache. The diagnostic build used for these runs produced archive SHA-256 `c06500242a499c810e7bfc7930d5ebba2beb9ee0750f664239e9fdbbd1108577`.

Under the macOS VM lock, set `SBXR_MEASURE_DYLIB` to the private staged dylib and run `mise run measure:diagnose trace`, `drop-cache`, or `order-8`. Only those recipes may substitute the dylib in the test install. The tagged daemon writes worker stderr only for the explicitly armed private trace file. The measurement evidence retains only the defined counter records. `uv run --no-project tasks/measure/summarize-reclaim.py RUN_DIR ...` emits the comparison. Use the uninstrumented production library for acceptance.
