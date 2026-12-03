Run: 47211398197
Tag: v0.1.1
Commit: a56abc7aab5640416ee26abde75d782dbc2eb4e8
record.json SHA-256: f5df737205297f2d0d42074ea08c2340454f18912f713b8fcb05d7116400d3c3
Darwin archive SHA-256: f967a27283138eb73ce4f24cb8418aaeb0ccd4db161b18fabddee11adda097e6

ProductName:		macOS
ProductVersion:		27.2.1
BuildVersion:		26B131
hw.model: Mac16,8
hw.memsize: 25769803776
W1: median strictly below 768 MiB; target 384 MiB. W2 shared slot, other lane-owned sbxr VMs stopped, quiet host not certified
slot=1
+ timeout 140m mise run test:measure
[test-measure] $ ~/dev/github.com/albertsko/sbxr-worktrees/v011/tasks/test-measure
Measurement evidence: /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/measure-raw/run.O4Hp2T
[test-e2e] $ ~/dev/github.com/albertsko/sbxr-worktrees/v011/tasks/test-e2e -run ^TestE2E$/^(initialize|stage5_measurements)$
[deps] $ ~/dev/github.com/albertsko/sbxr-worktrees/v011/tasks/deps/_default
mise all tools are installed
libkrun: source: verified cache for the pinned GitHub release
/Users/albertsko/.cache/sbxr/deps/libkrun/1.19.8-sbxr.5/darwin-arm64
image: arm64: cached
/Users/albertsko/.cache/sbxr/deps/image/df0d98b3ac28b1ab167cc3febae6183f/linux-arm64
[build] $ ~/dev/github.com/albertsko/sbxr-worktrees/v011/tasks/build
bin/sbxr: replacing existing signature
Finished in 2.57s
/Users/albertsko/dev/github.com/albertsko/sbxr-worktrees/v011/bin/sbxr-e2e.GR1zw5/bin/sbxr: replacing existing signature
=== RUN   TestE2E
=== RUN   TestE2E/initialize
=== RUN   TestE2E/stage5_measurements
    e2e_test.go:74: 3 off/idle pairs: median growth 483.0 MiB, range 146.1 MiB, median wake 2704 ms; target 384 MiB, hard limit 768 MiB, enforced=true
    stage5_measure_test.go:95: stage5_measurements: {"guest":{"cpus":2,"memory_mib":2048},"platform":"darwin/arm64","limit_enforced":true,"pair_count":3,"expected_pairs":3,"pairs":[{"data_state":"newly-created-host","spawn_marker_at":"2026-12-03T23:19:49.718056947+01:00","spawn_to_docker_info_ns":2465277053,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    37811.\nPages active:                                 378017.\nPages inactive:                               377016.\nPages speculative:                               840.\nPages throttled:                                   0.\nPages wired down:                             154456.\nPages purgeable:                                 160.\n\"Translation faults\":                     3981892674.\nPages copy-on-write:                       326998386.\nPages zero filled:                        1252802026.\nPages reactivated:                         129121756.\nPages purged:                                9560456.\nFile-backed pages:                            299962.\nAnonymous pages:                              455911.\nPages stored in compressor:                   911960.\nPages occupied by compressor:                 583538.\nDecompressions:                             88887269.\nCompressions:                              103577359.\nPageins:                                   104986194.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    11002.\nPages active:                                 391453.\nPages inactive:                               390115.\nPages speculative:                              1036.\nPages throttled:                                   0.\nPages wired down:                             154565.\nPages purgeable:                                 150.\n\"Translation faults\":                     3982043140.\nPages copy-on-write:                       327009349.\nPages zero filled:                        1252857010.\nPages reactivated:                         129121792.\nPages purged:                                9560486.\nFile-backed pages:                            290758.\nAnonymous pages:                              491846.\nPages stored in compressor:                   911880.\nPages occupied by compressor:                 583507.\nDecompressions:                             88887893.\nCompressions:                              103577359.\nPageins:                                   104988510.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n","off_bytes":19558318080,"on_bytes":20148518912,"growth_bytes":590200832,"docker_info_elapsed_ns":2573957500,"accepted_to_ready_ms":2503,"docker_info_to_idle_sample_ms":6730},{"data_state":"persistent","spawn_marker_at":"2026-12-03T23:19:59.581267403+01:00","spawn_to_docker_info_ns":2664678597,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    41596.\nPages active:                                 374659.\nPages inactive:                               376355.\nPages speculative:                              1040.\nPages throttled:                                   0.\nPages wired down:                             154530.\nPages purgeable:                                 200.\n\"Translation faults\":                     3982054375.\nPages copy-on-write:                       327010213.\nPages zero filled:                        1252861361.\nPages reactivated:                         129121792.\nPages purged:                                9560486.\nFile-backed pages:                            291369.\nAnonymous pages:                              460685.\nPages stored in compressor:                   911841.\nPages occupied by compressor:                 583498.\nDecompressions:                             88887934.\nCompressions:                              103577359.\nPageins:                                   104988519.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    17091.\nPages active:                                 386707.\nPages inactive:                               389740.\nPages speculative:                                81.\nPages throttled:                                   0.\nPages wired down:                             154569.\nPages purgeable:                                3257.\n\"Translation faults\":                     3982190254.\nPages copy-on-write:                       327019732.\nPages zero filled:                        1252923585.\nPages reactivated:                         129121792.\nPages purged:                                9560495.\nFile-backed pages:                            281908.\nAnonymous pages:                              494620.\nPages stored in compressor:                   911819.\nPages occupied by compressor:                 583490.\nDecompressions:                             88887950.\nCompressions:                              103577359.\nPageins:                                   104989122.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n","off_bytes":19636436992,"on_bytes":20142850048,"growth_bytes":506413056,"docker_info_elapsed_ns":2739743958,"accepted_to_ready_ms":2706,"docker_info_to_idle_sample_ms":6750},{"data_state":"persistent","spawn_marker_at":"2026-12-03T23:20:09.69678667+01:00","spawn_to_docker_info_ns":2664644330,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    47696.\nPages active:                                 370295.\nPages inactive:                               375682.\nPages speculative:                                81.\nPages throttled:                                   0.\nPages wired down:                             154434.\nPages purgeable:                                3001.\n\"Translation faults\":                     3982200308.\nPages copy-on-write:                       327020666.\nPages zero filled:                        1252926684.\nPages reactivated:                         129121792.\nPages purged:                                9560495.\nFile-backed pages:                            281939.\nAnonymous pages:                              464119.\nPages stored in compressor:                   911819.\nPages occupied by compressor:                 583490.\nDecompressions:                             88887950.\nCompressions:                              103577359.\nPageins:                                   104989126.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    22095.\nPages active:                                 386002.\nPages inactive:                               384993.\nPages speculative:                               656.\nPages throttled:                                   0.\nPages wired down:                             154448.\nPages purgeable:                                1310.\n\"Translation faults\":                     3982330466.\nPages copy-on-write:                       327029793.\nPages zero filled:                        1252976550.\nPages reactivated:                         129121792.\nPages purged:                                9560735.\nFile-backed pages:                            282557.\nAnonymous pages:                              489094.\nPages stored in compressor:                   911805.\nPages occupied by compressor:                 583484.\nDecompressions:                             88887964.\nCompressions:                              103577359.\nPageins:                                   104990202.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n","off_bytes":19645104128,"on_bytes":20082130944,"growth_bytes":437026816,"docker_info_elapsed_ns":2751495125,"accepted_to_ready_ms":2704,"docker_info_to_idle_sample_ms":6223}],"median_growth_bytes":506413056,"growth_range_bytes":153174016,"median_accepted_to_ready_ms":2704,"target_bytes":402653184,"limit_bytes":805306368,"within_target":false,"within_limit":true,"measurement_error":false,"stage":"complete","passed":true}
--- PASS: TestE2E (30.05s)
    --- PASS: TestE2E/initialize (0.98s)
    --- PASS: TestE2E/stage5_measurements (29.08s)
PASS
ok  	github.com/albertsko/sbxr/e2e	36.674s
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-client	[no test files]
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-image-cache	[no test files]
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-registry	[no test files]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/measurement	0.289s [no tests to run]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/registry	0.325s [no tests to run]
?   	github.com/albertsko/sbxr/e2e/internal/testclient	[no test files]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/testnet	0.247s [no tests to run]
+ rm -rf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/dockerm.h095LO


Source: /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/measure-raw/run.O4Hp2T/stage5-measurements.json
Pair 1 (newly-created-host): growth 562.86 MiB, spawn to Docker info 2.465 s, Docker info elapsed 2.574 s, accepted to ready 2503 ms
Pair 2 (persistent): growth 482.95 MiB, spawn to Docker info 2.665 s, Docker info elapsed 2.740 s, accepted to ready 2706 ms
Pair 3 (persistent): growth 416.78 MiB, spawn to Docker info 2.665 s, Docker info elapsed 2.751 s, accepted to ready 2704 ms
Median: 482.95 MiB. Range: 416.78 to 562.86 MiB (spread 146.08 MiB). 384 MiB target: FAIL. 768 MiB hard limit: PASS. Median accepted to ready: 2704 ms.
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
      "spawn_marker_at": "2026-12-03T23:19:49.718056947+01:00",
      "spawn_to_docker_info_ns": 2465277053,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    37811.\nPages active:                                 378017.\nPages inactive:                               377016.\nPages speculative:                               840.\nPages throttled:                                   0.\nPages wired down:                             154456.\nPages purgeable:                                 160.\n\"Translation faults\":                     3981892674.\nPages copy-on-write:                       326998386.\nPages zero filled:                        1252802026.\nPages reactivated:                         129121756.\nPages purged:                                9560456.\nFile-backed pages:                            299962.\nAnonymous pages:                              455911.\nPages stored in compressor:                   911960.\nPages occupied by compressor:                 583538.\nDecompressions:                             88887269.\nCompressions:                              103577359.\nPageins:                                   104986194.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    11002.\nPages active:                                 391453.\nPages inactive:                               390115.\nPages speculative:                              1036.\nPages throttled:                                   0.\nPages wired down:                             154565.\nPages purgeable:                                 150.\n\"Translation faults\":                     3982043140.\nPages copy-on-write:                       327009349.\nPages zero filled:                        1252857010.\nPages reactivated:                         129121792.\nPages purged:                                9560486.\nFile-backed pages:                            290758.\nAnonymous pages:                              491846.\nPages stored in compressor:                   911880.\nPages occupied by compressor:                 583507.\nDecompressions:                             88887893.\nCompressions:                              103577359.\nPageins:                                   104988510.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n",
      "off_bytes": 19558318080,
      "on_bytes": 20148518912,
      "growth_bytes": 590200832,
      "docker_info_elapsed_ns": 2573957500,
      "accepted_to_ready_ms": 2503,
      "docker_info_to_idle_sample_ms": 6730
    },
    {
      "data_state": "persistent",
      "spawn_marker_at": "2026-12-03T23:19:59.581267403+01:00",
      "spawn_to_docker_info_ns": 2664678597,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    41596.\nPages active:                                 374659.\nPages inactive:                               376355.\nPages speculative:                              1040.\nPages throttled:                                   0.\nPages wired down:                             154530.\nPages purgeable:                                 200.\n\"Translation faults\":                     3982054375.\nPages copy-on-write:                       327010213.\nPages zero filled:                        1252861361.\nPages reactivated:                         129121792.\nPages purged:                                9560486.\nFile-backed pages:                            291369.\nAnonymous pages:                              460685.\nPages stored in compressor:                   911841.\nPages occupied by compressor:                 583498.\nDecompressions:                             88887934.\nCompressions:                              103577359.\nPageins:                                   104988519.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    17091.\nPages active:                                 386707.\nPages inactive:                               389740.\nPages speculative:                                81.\nPages throttled:                                   0.\nPages wired down:                             154569.\nPages purgeable:                                3257.\n\"Translation faults\":                     3982190254.\nPages copy-on-write:                       327019732.\nPages zero filled:                        1252923585.\nPages reactivated:                         129121792.\nPages purged:                                9560495.\nFile-backed pages:                            281908.\nAnonymous pages:                              494620.\nPages stored in compressor:                   911819.\nPages occupied by compressor:                 583490.\nDecompressions:                             88887950.\nCompressions:                              103577359.\nPageins:                                   104989122.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n",
      "off_bytes": 19636436992,
      "on_bytes": 20142850048,
      "growth_bytes": 506413056,
      "docker_info_elapsed_ns": 2739743958,
      "accepted_to_ready_ms": 2706,
      "docker_info_to_idle_sample_ms": 6750
    },
    {
      "data_state": "persistent",
      "spawn_marker_at": "2026-12-03T23:20:09.69678667+01:00",
      "spawn_to_docker_info_ns": 2664644330,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    47696.\nPages active:                                 370295.\nPages inactive:                               375682.\nPages speculative:                                81.\nPages throttled:                                   0.\nPages wired down:                             154434.\nPages purgeable:                                3001.\n\"Translation faults\":                     3982200308.\nPages copy-on-write:                       327020666.\nPages zero filled:                        1252926684.\nPages reactivated:                         129121792.\nPages purged:                                9560495.\nFile-backed pages:                            281939.\nAnonymous pages:                              464119.\nPages stored in compressor:                   911819.\nPages occupied by compressor:                 583490.\nDecompressions:                             88887950.\nCompressions:                              103577359.\nPageins:                                   104989126.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    22095.\nPages active:                                 386002.\nPages inactive:                               384993.\nPages speculative:                               656.\nPages throttled:                                   0.\nPages wired down:                             154448.\nPages purgeable:                                1310.\n\"Translation faults\":                     3982330466.\nPages copy-on-write:                       327029793.\nPages zero filled:                        1252976550.\nPages reactivated:                         129121792.\nPages purged:                                9560735.\nFile-backed pages:                            282557.\nAnonymous pages:                              489094.\nPages stored in compressor:                   911805.\nPages occupied by compressor:                 583484.\nDecompressions:                             88887964.\nCompressions:                              103577359.\nPageins:                                   104990202.\nPageouts:                                      62400.\nSwapins:                                        8959.\nSwapouts:                                      24848.\n",
      "off_bytes": 19645104128,
      "on_bytes": 20082130944,
      "growth_bytes": 437026816,
      "docker_info_elapsed_ns": 2751495125,
      "accepted_to_ready_ms": 2704,
      "docker_info_to_idle_sample_ms": 6223
    }
  ],
  "median_growth_bytes": 506413056,
  "growth_range_bytes": 153174016,
  "median_accepted_to_ready_ms": 2704,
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
