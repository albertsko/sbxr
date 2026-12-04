Run: 47340094158
Tag: v0.1.3
Commit: 7014dd34e6aaf76479aee4dfe5d339db63d07526
record.json SHA-256: 28b4b3e282ee2038e74b899c44bfb256c73453e6883b8c38267689baf21b7bd5
Darwin archive SHA-256: e6bf0c87ba70ad26effe28a910eaa6a8873b24776f1ff9b90ea49b617d31cd58

ProductName:		macOS
ProductVersion:		27.2.1
BuildVersion:		26B131
hw.model: Mac16,8
hw.memsize: 25769803776
W1: median strictly below 768 MiB; target 384 MiB. W2 shared slot, other lane-owned sbxr VMs stopped, quiet host not certified
slot=1
+ timeout 140m mise run test:measure
[test-measure] $ ~/dev/github.com/albertsko/sbxr-worktrees/v013/tasks/test-measure
Measurement evidence: /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/960c0531-dc5f-4073-926d-9fd22ecc8022/scratchpad/v013/measure-raw/run.KWjoPC
[test-e2e] $ ~/dev/github.com/albertsko/sbxr-worktrees/v013/tasks/test-e2e -run ^TestE2E$/^(initialize|stage5_measurements)$
[deps] $ ~/dev/github.com/albertsko/sbxr-worktrees/v013/tasks/deps/_default
mise all tools are installed
libkrun: source: verified cache for the pinned GitHub release
/Users/albertsko/.cache/sbxr/deps/libkrun/1.19.8-sbxr.5/darwin-arm64
image: arm64: cached
/Users/albertsko/.cache/sbxr/deps/image/69a5c021044a6ba075f16b69a9a1ba17/linux-arm64
[build] $ ~/dev/github.com/albertsko/sbxr-worktrees/v013/tasks/build
bin/sbxr: replacing existing signature
Finished in 2.93s
/Users/albertsko/dev/github.com/albertsko/sbxr-worktrees/v013/bin/sbxr-e2e.ammChE/bin/sbxr: replacing existing signature
=== RUN   TestE2E
=== RUN   TestE2E/initialize
=== RUN   TestE2E/stage5_measurements
    e2e_test.go:76: 3 off/idle pairs: median growth 591.9 MiB, range 185.9 MiB, median wake 2706 ms; target 384 MiB, hard limit 768 MiB, enforced=true
    stage5_measure_test.go:95: stage5_measurements: {"guest":{"cpus":2,"memory_mib":2048},"platform":"darwin/arm64","limit_enforced":true,"pair_count":3,"expected_pairs":3,"pairs":[{"data_state":"newly-created-host","spawn_marker_at":"2026-12-04T14:54:18.101237407+01:00","spawn_to_docker_info_ns":2664101593,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    41423.\nPages active:                                 344022.\nPages inactive:                               342400.\nPages speculative:                              1247.\nPages throttled:                                   0.\nPages wired down:                             157838.\nPages purgeable:                                2744.\n\"Translation faults\":                     4134868147.\nPages copy-on-write:                       345385307.\nPages zero filled:                        1313951586.\nPages reactivated:                         134193695.\nPages purged:                               10196913.\nFile-backed pages:                            307145.\nAnonymous pages:                              380524.\nPages stored in compressor:                   988297.\nPages occupied by compressor:                 644748.\nDecompressions:                             92519143.\nCompressions:                              107799082.\nPageins:                                   110027503.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    13245.\nPages active:                                 365395.\nPages inactive:                               362658.\nPages speculative:                              1582.\nPages throttled:                                   0.\nPages wired down:                             157710.\nPages purgeable:                                 214.\n\"Translation faults\":                     4135093927.\nPages copy-on-write:                       345400969.\nPages zero filled:                        1314014087.\nPages reactivated:                         134193744.\nPages purged:                               10197447.\nFile-backed pages:                            292517.\nAnonymous pages:                              437118.\nPages stored in compressor:                   960533.\nPages occupied by compressor:                 631088.\nDecompressions:                             92546182.\nCompressions:                              107799082.\nPageins:                                   110030258.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n","off_bytes":19339116544,"on_bytes":20081901568,"growth_bytes":742785024,"docker_info_elapsed_ns":2778746583,"accepted_to_ready_ms":2707,"docker_info_to_idle_sample_ms":6236},{"data_state":"persistent","spawn_marker_at":"2026-12-04T14:54:27.692722714+01:00","spawn_to_docker_info_ns":2664510286,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    44260.\nPages active:                                 349076.\nPages inactive:                               348224.\nPages speculative:                              1582.\nPages throttled:                                   0.\nPages wired down:                             157584.\nPages purgeable:                                 214.\n\"Translation faults\":                     4135104402.\nPages copy-on-write:                       345401860.\nPages zero filled:                        1314016861.\nPages reactivated:                         134193744.\nPages purged:                               10197447.\nFile-backed pages:                            293058.\nAnonymous pages:                              405824.\nPages stored in compressor:                   960192.\nPages occupied by compressor:                 630952.\nDecompressions:                             92546534.\nCompressions:                              107799082.\nPageins:                                   110030262.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    11328.\nPages active:                                 366328.\nPages inactive:                               364733.\nPages speculative:                               884.\nPages throttled:                                   0.\nPages wired down:                             158073.\nPages purgeable:                                 217.\n\"Translation faults\":                     4135259957.\nPages copy-on-write:                       345413921.\nPages zero filled:                        1314072138.\nPages reactivated:                         134193744.\nPages purged:                               10197456.\nFile-backed pages:                            292550.\nAnonymous pages:                              439395.\nPages stored in compressor:                   958442.\nPages occupied by compressor:                 630332.\nDecompressions:                             92548334.\nCompressions:                              107799082.\nPageins:                                   110031084.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n","off_bytes":19564888064,"on_bytes":20112719872,"growth_bytes":547831808,"docker_info_elapsed_ns":2741747459,"accepted_to_ready_ms":2706,"docker_info_to_idle_sample_ms":5725},{"data_state":"persistent","spawn_marker_at":"2026-12-04T14:54:36.871304782+01:00","spawn_to_docker_info_ns":2665207218,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    41852.\nPages active:                                 351152.\nPages inactive:                               350171.\nPages speculative:                               886.\nPages throttled:                                   0.\nPages wired down:                             157535.\nPages purgeable:                                 222.\n\"Translation faults\":                     4135270484.\nPages copy-on-write:                       345414802.\nPages zero filled:                        1314074926.\nPages reactivated:                         134193744.\nPages purged:                               10197456.\nFile-backed pages:                            292573.\nAnonymous pages:                              409636.\nPages stored in compressor:                   957943.\nPages occupied by compressor:                 630082.\nDecompressions:                             92548847.\nCompressions:                              107799082.\nPageins:                                   110031092.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    11941.\nPages active:                                 366476.\nPages inactive:                               363930.\nPages speculative:                              2274.\nPages throttled:                                   0.\nPages wired down:                             157676.\nPages purgeable:                                 551.\n\"Translation faults\":                     4135447536.\nPages copy-on-write:                       345428117.\nPages zero filled:                        1314134724.\nPages reactivated:                         134193744.\nPages purged:                               10197488.\nFile-backed pages:                            284275.\nAnonymous pages:                              448405.\nPages stored in compressor:                   955562.\nPages occupied by compressor:                 629381.\nDecompressions:                             92551136.\nCompressions:                              107799082.\nPageins:                                   110044488.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n","off_bytes":19612155904,"on_bytes":20232781824,"growth_bytes":620625920,"docker_info_elapsed_ns":2751139709,"accepted_to_ready_ms":2706,"docker_info_to_idle_sample_ms":6772}],"median_growth_bytes":620625920,"growth_range_bytes":194953216,"median_accepted_to_ready_ms":2706,"target_bytes":402653184,"limit_bytes":805306368,"within_target":false,"within_limit":true,"measurement_error":false,"stage":"complete","passed":true}
--- PASS: TestE2E (29.22s)
    --- PASS: TestE2E/initialize (0.80s)
    --- PASS: TestE2E/stage5_measurements (28.42s)
PASS
ok  	github.com/albertsko/sbxr/e2e	36.383s
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-client	[no test files]
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-image-cache	[no test files]
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-registry	[no test files]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/measurement	0.193s [no tests to run]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/registry	0.242s [no tests to run]
?   	github.com/albertsko/sbxr/e2e/internal/testclient	[no test files]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/testnet	0.247s [no tests to run]
+ rm -rf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/960c0531-dc5f-4073-926d-9fd22ecc8022/scratchpad/v013/dockerm.0cWlq6


Source: /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/960c0531-dc5f-4073-926d-9fd22ecc8022/scratchpad/v013/measure-raw/run.KWjoPC/stage5-measurements.json
Pair 1 (newly-created-host): growth 708.38 MiB, spawn to Docker info 2.664 s, Docker info elapsed 2.779 s, accepted to ready 2707 ms
Pair 2 (persistent): growth 522.45 MiB, spawn to Docker info 2.665 s, Docker info elapsed 2.742 s, accepted to ready 2706 ms
Pair 3 (persistent): growth 591.88 MiB, spawn to Docker info 2.665 s, Docker info elapsed 2.751 s, accepted to ready 2706 ms
Median: 591.88 MiB. Range: 522.45 to 708.38 MiB (spread 185.92 MiB). 384 MiB target: FAIL. 768 MiB hard limit: PASS. Median accepted to ready: 2706 ms.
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
      "spawn_marker_at": "2026-12-04T14:54:18.101237407+01:00",
      "spawn_to_docker_info_ns": 2664101593,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    41423.\nPages active:                                 344022.\nPages inactive:                               342400.\nPages speculative:                              1247.\nPages throttled:                                   0.\nPages wired down:                             157838.\nPages purgeable:                                2744.\n\"Translation faults\":                     4134868147.\nPages copy-on-write:                       345385307.\nPages zero filled:                        1313951586.\nPages reactivated:                         134193695.\nPages purged:                               10196913.\nFile-backed pages:                            307145.\nAnonymous pages:                              380524.\nPages stored in compressor:                   988297.\nPages occupied by compressor:                 644748.\nDecompressions:                             92519143.\nCompressions:                              107799082.\nPageins:                                   110027503.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    13245.\nPages active:                                 365395.\nPages inactive:                               362658.\nPages speculative:                              1582.\nPages throttled:                                   0.\nPages wired down:                             157710.\nPages purgeable:                                 214.\n\"Translation faults\":                     4135093927.\nPages copy-on-write:                       345400969.\nPages zero filled:                        1314014087.\nPages reactivated:                         134193744.\nPages purged:                               10197447.\nFile-backed pages:                            292517.\nAnonymous pages:                              437118.\nPages stored in compressor:                   960533.\nPages occupied by compressor:                 631088.\nDecompressions:                             92546182.\nCompressions:                              107799082.\nPageins:                                   110030258.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n",
      "off_bytes": 19339116544,
      "on_bytes": 20081901568,
      "growth_bytes": 742785024,
      "docker_info_elapsed_ns": 2778746583,
      "accepted_to_ready_ms": 2707,
      "docker_info_to_idle_sample_ms": 6236
    },
    {
      "data_state": "persistent",
      "spawn_marker_at": "2026-12-04T14:54:27.692722714+01:00",
      "spawn_to_docker_info_ns": 2664510286,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    44260.\nPages active:                                 349076.\nPages inactive:                               348224.\nPages speculative:                              1582.\nPages throttled:                                   0.\nPages wired down:                             157584.\nPages purgeable:                                 214.\n\"Translation faults\":                     4135104402.\nPages copy-on-write:                       345401860.\nPages zero filled:                        1314016861.\nPages reactivated:                         134193744.\nPages purged:                               10197447.\nFile-backed pages:                            293058.\nAnonymous pages:                              405824.\nPages stored in compressor:                   960192.\nPages occupied by compressor:                 630952.\nDecompressions:                             92546534.\nCompressions:                              107799082.\nPageins:                                   110030262.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    11328.\nPages active:                                 366328.\nPages inactive:                               364733.\nPages speculative:                               884.\nPages throttled:                                   0.\nPages wired down:                             158073.\nPages purgeable:                                 217.\n\"Translation faults\":                     4135259957.\nPages copy-on-write:                       345413921.\nPages zero filled:                        1314072138.\nPages reactivated:                         134193744.\nPages purged:                               10197456.\nFile-backed pages:                            292550.\nAnonymous pages:                              439395.\nPages stored in compressor:                   958442.\nPages occupied by compressor:                 630332.\nDecompressions:                             92548334.\nCompressions:                              107799082.\nPageins:                                   110031084.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n",
      "off_bytes": 19564888064,
      "on_bytes": 20112719872,
      "growth_bytes": 547831808,
      "docker_info_elapsed_ns": 2741747459,
      "accepted_to_ready_ms": 2706,
      "docker_info_to_idle_sample_ms": 5725
    },
    {
      "data_state": "persistent",
      "spawn_marker_at": "2026-12-04T14:54:36.871304782+01:00",
      "spawn_to_docker_info_ns": 2665207218,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    41852.\nPages active:                                 351152.\nPages inactive:                               350171.\nPages speculative:                               886.\nPages throttled:                                   0.\nPages wired down:                             157535.\nPages purgeable:                                 222.\n\"Translation faults\":                     4135270484.\nPages copy-on-write:                       345414802.\nPages zero filled:                        1314074926.\nPages reactivated:                         134193744.\nPages purged:                               10197456.\nFile-backed pages:                            292573.\nAnonymous pages:                              409636.\nPages stored in compressor:                   957943.\nPages occupied by compressor:                 630082.\nDecompressions:                             92548847.\nCompressions:                              107799082.\nPageins:                                   110031092.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    11941.\nPages active:                                 366476.\nPages inactive:                               363930.\nPages speculative:                              2274.\nPages throttled:                                   0.\nPages wired down:                             157676.\nPages purgeable:                                 551.\n\"Translation faults\":                     4135447536.\nPages copy-on-write:                       345428117.\nPages zero filled:                        1314134724.\nPages reactivated:                         134193744.\nPages purged:                               10197488.\nFile-backed pages:                            284275.\nAnonymous pages:                              448405.\nPages stored in compressor:                   955562.\nPages occupied by compressor:                 629381.\nDecompressions:                             92551136.\nCompressions:                              107799082.\nPageins:                                   110044488.\nPageouts:                                      63132.\nSwapins:                                        9594.\nSwapouts:                                      24848.\n",
      "off_bytes": 19612155904,
      "on_bytes": 20232781824,
      "growth_bytes": 620625920,
      "docker_info_elapsed_ns": 2751139709,
      "accepted_to_ready_ms": 2706,
      "docker_info_to_idle_sample_ms": 6772
    }
  ],
  "median_growth_bytes": 620625920,
  "growth_range_bytes": 194953216,
  "median_accepted_to_ready_ms": 2706,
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
