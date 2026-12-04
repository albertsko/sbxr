Run: 47305507823
Tag: v0.1.2
Commit: 08c6495c7645d4d86772f202194e3f0fdfbae4c4
record.json SHA-256: 7a06215be7cf6a7a42105640c576327125f0de974e196b1b259e0cdb13151003
Darwin archive SHA-256: 7ae2add81d2d8ec641452b8ffb6c24a7c24173e0337fb47d634465b903179536

ProductName:		macOS
ProductVersion:		27.2.1
BuildVersion:		26B131
hw.model: Mac16,8
hw.memsize: 25769803776
W1: median strictly below 768 MiB; target 384 MiB. W2 shared slot, other lane-owned sbxr VMs stopped, quiet host not certified
slot=1
+ timeout 140m mise run test:measure
[test-measure] $ ~/dev/github.com/albertsko/sbxr-worktrees/v012/tasks/test-measure
Measurement evidence: /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/measure-raw/run.d8S91F
[test-e2e] $ ~/dev/github.com/albertsko/sbxr-worktrees/v012/tasks/test-e2e -run ^TestE2E$/^(initialize|stage5_measurements)$
[deps] $ ~/dev/github.com/albertsko/sbxr-worktrees/v012/tasks/deps/_default
mise all tools are installed
libkrun: source: verified cache for the pinned GitHub release
/Users/albertsko/.cache/sbxr/deps/libkrun/1.19.8-sbxr.5/darwin-arm64
image: arm64: cached
/Users/albertsko/.cache/sbxr/deps/image/df0d98b3ac28b1ab167cc3febae6183f/linux-arm64
[build] $ ~/dev/github.com/albertsko/sbxr-worktrees/v012/tasks/build
bin/sbxr: replacing existing signature
Finished in 2.63s
/Users/albertsko/dev/github.com/albertsko/sbxr-worktrees/v012/bin/sbxr-e2e.IgR4va/bin/sbxr: replacing existing signature
=== RUN   TestE2E
=== RUN   TestE2E/initialize
=== RUN   TestE2E/stage5_measurements
    e2e_test.go:74: 3 off/idle pairs: median growth 502.0 MiB, range 80.0 MiB, median wake 2703 ms; target 384 MiB, hard limit 768 MiB, enforced=true
    stage5_measure_test.go:95: stage5_measurements: {"guest":{"cpus":2,"memory_mib":2048},"platform":"darwin/arm64","limit_enforced":true,"pair_count":3,"expected_pairs":3,"pairs":[{"data_state":"newly-created-host","spawn_marker_at":"2026-12-04T11:21:41.700813063+01:00","spawn_to_docker_info_ns":2462832937,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    41704.\nPages active:                                 388341.\nPages inactive:                               387487.\nPages speculative:                               888.\nPages throttled:                                   0.\nPages wired down:                             167629.\nPages purgeable:                                  46.\n\"Translation faults\":                     4043035454.\nPages copy-on-write:                       334532681.\nPages zero filled:                        1277730339.\nPages reactivated:                         129619755.\nPages purged:                                9768506.\nFile-backed pages:                            305251.\nAnonymous pages:                              471465.\nPages stored in compressor:                   818713.\nPages occupied by compressor:                 545629.\nDecompressions:                             89143063.\nCompressions:                              103751309.\nPageins:                                   107013571.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    12453.\nPages active:                                 403881.\nPages inactive:                               402608.\nPages speculative:                               960.\nPages throttled:                                   0.\nPages wired down:                             167656.\nPages purgeable:                                  43.\n\"Translation faults\":                     4043181048.\nPages copy-on-write:                       334543414.\nPages zero filled:                        1277782724.\nPages reactivated:                         129619855.\nPages purged:                                9768556.\nFile-backed pages:                            298725.\nAnonymous pages:                              508724.\nPages stored in compressor:                   815119.\nPages occupied by compressor:                 544120.\nDecompressions:                             89146777.\nCompressions:                              103751430.\nPageins:                                   107015718.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n","off_bytes":19409747968,"on_bytes":19995967488,"growth_bytes":586219520,"docker_info_elapsed_ns":2570669541,"accepted_to_ready_ms":2502,"docker_info_to_idle_sample_ms":6722},{"data_state":"persistent","spawn_marker_at":"2026-12-04T11:21:51.520111175+01:00","spawn_to_docker_info_ns":2663385825,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    44900.\nPages active:                                 385383.\nPages inactive:                               388807.\nPages speculative:                               960.\nPages throttled:                                   0.\nPages wired down:                             167520.\nPages purgeable:                                  43.\n\"Translation faults\":                     4043189625.\nPages copy-on-write:                       334544115.\nPages zero filled:                        1277785170.\nPages reactivated:                         129619892.\nPages purged:                                9768556.\nFile-backed pages:                            299276.\nAnonymous pages:                              475874.\nPages stored in compressor:                   815077.\nPages occupied by compressor:                 544108.\nDecompressions:                             89146819.\nCompressions:                              103751430.\nPageins:                                   107015721.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    13978.\nPages active:                                 403284.\nPages inactive:                               401847.\nPages speculative:                              1050.\nPages throttled:                                   0.\nPages wired down:                             167652.\nPages purgeable:                                 111.\n\"Translation faults\":                     4043329760.\nPages copy-on-write:                       334554474.\nPages zero filled:                        1277836973.\nPages reactivated:                         129619894.\nPages purged:                                9768556.\nFile-backed pages:                            299472.\nAnonymous pages:                              506709.\nPages stored in compressor:                   814601.\nPages occupied by compressor:                 543867.\nDecompressions:                             89147269.\nCompressions:                              103751430.\nPageins:                                   107016350.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n","off_bytes":19455328256,"on_bytes":19957628928,"growth_bytes":502300672,"docker_info_elapsed_ns":2740356334,"accepted_to_ready_ms":2705,"docker_info_to_idle_sample_ms":6750},{"data_state":"persistent","spawn_marker_at":"2026-12-04T11:22:01.623097554+01:00","spawn_to_docker_info_ns":2663654446,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    44001.\nPages active:                                 385501.\nPages inactive:                               389745.\nPages speculative:                              1050.\nPages throttled:                                   0.\nPages wired down:                             167517.\nPages purgeable:                                 111.\n\"Translation faults\":                     4043339425.\nPages copy-on-write:                       334555356.\nPages zero filled:                        1277839811.\nPages reactivated:                         129619894.\nPages purged:                                9768556.\nFile-backed pages:                            299502.\nAnonymous pages:                              476794.\nPages stored in compressor:                   814600.\nPages occupied by compressor:                 543864.\nDecompressions:                             89147270.\nCompressions:                              103751430.\nPageins:                                   107016354.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    12096.\nPages active:                                 404370.\nPages inactive:                               403261.\nPages speculative:                               638.\nPages throttled:                                   0.\nPages wired down:                             167581.\nPages purgeable:                                 150.\n\"Translation faults\":                     4043475978.\nPages copy-on-write:                       334565126.\nPages zero filled:                        1277891130.\nPages reactivated:                         129619894.\nPages purged:                                9768562.\nFile-backed pages:                            299239.\nAnonymous pages:                              509030.\nPages stored in compressor:                   814163.\nPages occupied by compressor:                 543732.\nDecompressions:                             89147708.\nCompressions:                              103751430.\nPageins:                                   107017031.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n","off_bytes":19465240576,"on_bytes":19991642112,"growth_bytes":526401536,"docker_info_elapsed_ns":2738960625,"accepted_to_ready_ms":2703,"docker_info_to_idle_sample_ms":6752}],"median_growth_bytes":526401536,"growth_range_bytes":83918848,"median_accepted_to_ready_ms":2703,"target_bytes":402653184,"limit_bytes":805306368,"within_target":false,"within_limit":true,"measurement_error":false,"stage":"complete","passed":true}
--- PASS: TestE2E (30.16s)
    --- PASS: TestE2E/initialize (0.60s)
    --- PASS: TestE2E/stage5_measurements (29.56s)
PASS
ok  	github.com/albertsko/sbxr/e2e	36.484s
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-client	[no test files]
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-image-cache	[no test files]
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-registry	[no test files]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/measurement	0.194s [no tests to run]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/registry	0.240s [no tests to run]
?   	github.com/albertsko/sbxr/e2e/internal/testclient	[no test files]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/testnet	0.251s [no tests to run]
+ rm -rf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/dockerm.CE4XrL


Source: /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/measure-raw/run.d8S91F/stage5-measurements.json
Pair 1 (newly-created-host): growth 559.06 MiB, spawn to Docker info 2.463 s, Docker info elapsed 2.571 s, accepted to ready 2502 ms
Pair 2 (persistent): growth 479.03 MiB, spawn to Docker info 2.663 s, Docker info elapsed 2.740 s, accepted to ready 2705 ms
Pair 3 (persistent): growth 502.02 MiB, spawn to Docker info 2.664 s, Docker info elapsed 2.739 s, accepted to ready 2703 ms
Median: 502.02 MiB. Range: 479.03 to 559.06 MiB (spread 80.03 MiB). 384 MiB target: FAIL. 768 MiB hard limit: PASS. Median accepted to ready: 2703 ms.
Raw off/on counters and pair records:
```json
{
  "guest": {
    "cpus": 2,
    "memory_mib": 2048
  },
  "platform": "darwin/arm64",
  "limit_enforced": true,
  "pair_count": 3,
  "expected_pairs": 3,
  "pairs": [
    {
      "data_state": "newly-created-host",
      "spawn_marker_at": "2026-12-04T11:21:41.700813063+01:00",
      "spawn_to_docker_info_ns": 2462832937,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    41704.\nPages active:                                 388341.\nPages inactive:                               387487.\nPages speculative:                               888.\nPages throttled:                                   0.\nPages wired down:                             167629.\nPages purgeable:                                  46.\n\"Translation faults\":                     4043035454.\nPages copy-on-write:                       334532681.\nPages zero filled:                        1277730339.\nPages reactivated:                         129619755.\nPages purged:                                9768506.\nFile-backed pages:                            305251.\nAnonymous pages:                              471465.\nPages stored in compressor:                   818713.\nPages occupied by compressor:                 545629.\nDecompressions:                             89143063.\nCompressions:                              103751309.\nPageins:                                   107013571.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    12453.\nPages active:                                 403881.\nPages inactive:                               402608.\nPages speculative:                               960.\nPages throttled:                                   0.\nPages wired down:                             167656.\nPages purgeable:                                  43.\n\"Translation faults\":                     4043181048.\nPages copy-on-write:                       334543414.\nPages zero filled:                        1277782724.\nPages reactivated:                         129619855.\nPages purged:                                9768556.\nFile-backed pages:                            298725.\nAnonymous pages:                              508724.\nPages stored in compressor:                   815119.\nPages occupied by compressor:                 544120.\nDecompressions:                             89146777.\nCompressions:                              103751430.\nPageins:                                   107015718.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n",
      "off_bytes": 19409747968,
      "on_bytes": 19995967488,
      "growth_bytes": 586219520,
      "docker_info_elapsed_ns": 2570669541,
      "accepted_to_ready_ms": 2502,
      "docker_info_to_idle_sample_ms": 6722
    },
    {
      "data_state": "persistent",
      "spawn_marker_at": "2026-12-04T11:21:51.520111175+01:00",
      "spawn_to_docker_info_ns": 2663385825,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    44900.\nPages active:                                 385383.\nPages inactive:                               388807.\nPages speculative:                               960.\nPages throttled:                                   0.\nPages wired down:                             167520.\nPages purgeable:                                  43.\n\"Translation faults\":                     4043189625.\nPages copy-on-write:                       334544115.\nPages zero filled:                        1277785170.\nPages reactivated:                         129619892.\nPages purged:                                9768556.\nFile-backed pages:                            299276.\nAnonymous pages:                              475874.\nPages stored in compressor:                   815077.\nPages occupied by compressor:                 544108.\nDecompressions:                             89146819.\nCompressions:                              103751430.\nPageins:                                   107015721.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    13978.\nPages active:                                 403284.\nPages inactive:                               401847.\nPages speculative:                              1050.\nPages throttled:                                   0.\nPages wired down:                             167652.\nPages purgeable:                                 111.\n\"Translation faults\":                     4043329760.\nPages copy-on-write:                       334554474.\nPages zero filled:                        1277836973.\nPages reactivated:                         129619894.\nPages purged:                                9768556.\nFile-backed pages:                            299472.\nAnonymous pages:                              506709.\nPages stored in compressor:                   814601.\nPages occupied by compressor:                 543867.\nDecompressions:                             89147269.\nCompressions:                              103751430.\nPageins:                                   107016350.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n",
      "off_bytes": 19455328256,
      "on_bytes": 19957628928,
      "growth_bytes": 502300672,
      "docker_info_elapsed_ns": 2740356334,
      "accepted_to_ready_ms": 2705,
      "docker_info_to_idle_sample_ms": 6750
    },
    {
      "data_state": "persistent",
      "spawn_marker_at": "2026-12-04T11:22:01.623097554+01:00",
      "spawn_to_docker_info_ns": 2663654446,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    44001.\nPages active:                                 385501.\nPages inactive:                               389745.\nPages speculative:                              1050.\nPages throttled:                                   0.\nPages wired down:                             167517.\nPages purgeable:                                 111.\n\"Translation faults\":                     4043339425.\nPages copy-on-write:                       334555356.\nPages zero filled:                        1277839811.\nPages reactivated:                         129619894.\nPages purged:                                9768556.\nFile-backed pages:                            299502.\nAnonymous pages:                              476794.\nPages stored in compressor:                   814600.\nPages occupied by compressor:                 543864.\nDecompressions:                             89147270.\nCompressions:                              103751430.\nPageins:                                   107016354.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    12096.\nPages active:                                 404370.\nPages inactive:                               403261.\nPages speculative:                               638.\nPages throttled:                                   0.\nPages wired down:                             167581.\nPages purgeable:                                 150.\n\"Translation faults\":                     4043475978.\nPages copy-on-write:                       334565126.\nPages zero filled:                        1277891130.\nPages reactivated:                         129619894.\nPages purged:                                9768562.\nFile-backed pages:                            299239.\nAnonymous pages:                              509030.\nPages stored in compressor:                   814163.\nPages occupied by compressor:                 543732.\nDecompressions:                             89147708.\nCompressions:                              103751430.\nPageins:                                   107017031.\nPageouts:                                      62606.\nSwapins:                                        9218.\nSwapouts:                                      24848.\n",
      "off_bytes": 19465240576,
      "on_bytes": 19991642112,
      "growth_bytes": 526401536,
      "docker_info_elapsed_ns": 2738960625,
      "accepted_to_ready_ms": 2703,
      "docker_info_to_idle_sample_ms": 6752
    }
  ],
  "median_growth_bytes": 526401536,
  "growth_range_bytes": 83918848,
  "median_accepted_to_ready_ms": 2703,
  "target_bytes": 402653184,
  "limit_bytes": 805306368,
  "within_target": false,
  "within_limit": true,
  "measurement_error": false,
  "stage": "complete",
  "passed": true
}
```

Task exit: 0. No measurement worker remained. Default launchd service absent (lookup 113).
