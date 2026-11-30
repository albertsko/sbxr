Run: 46528851630
Tag: v0.1.0
Commit: c1bbe81fe4ed0cf10758733e0c73b6ff5d188b8c
record.json SHA-256: d1f699b966cdce372afd7635d2ee7e2dbd66ec4bba9b74a729824731e9270621
Darwin archive SHA-256: 149bbe3d03791c461eda71418d28954df2161f9e1fe35276effca4f6fa72958f

ProductName:		macOS
ProductVersion:		27.2.1
BuildVersion:		26B131
hw.model: Mac16,8
hw.memsize: 25769803776
W1: median strictly below 768 MiB; target 384 MiB. W2 shared slot, other lane-owned sbxr VMs stopped, quiet host not certified
slot=1
+ timeout 140m mise run test:measure
[test-measure] $ ~/dev/github.com/albertsko/sbxr-worktrees/v010/tasks/test-measure
Measurement evidence: /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/dd16e0bc-74e5-4e8c-924a-91016d1d90d0/scratchpad/v010/measure-raw/run.jA6HPt
[test-e2e] $ ~/dev/github.com/albertsko/sbxr-worktrees/v010/tasks/test-e2e -run ^TestE2E$/^(initialize|stage5_measurements)$
[deps] $ ~/dev/github.com/albertsko/sbxr-worktrees/v010/tasks/deps/_default
mise all tools are installed
libkrun: source: verified cache for the pinned GitHub release
/Users/albertsko/.cache/sbxr/deps/libkrun/1.19.8-sbxr.5/darwin-arm64
  % Total    % Received % Xferd  Average Speed   Time    Time     Time  Current
                                 Dload  Upload   Total   Spent    Left  Speed
  0     0    0     0    0     0      0      0 --:--:-- --:--:-- --:--:--     0  0     0    0     0    0     0      0      0 --:--:-- --:--:-- --:--:--     0
  9 7403k    9  682k    0     0   735k      0  0:00:10 --:--:--  0:00:10  735k100 7403k  100 7403k    0     0  6120k      0  0:00:01  0:00:01 --:--:-- 23.4M
image: arm64: snapshot indexes

image: arm64: rootfs tar

image: arm64: rootfs OCI layout with rewrite-timestamp
sha256:cbfc571a796ae42fe5b04018f0cc637a30fc0165f601583954cc1f2b39c1e245
image: arm64: kernel and initramfs

image: arm64: ext4 root image

/Users/albertsko/.cache/sbxr/deps/image/df0d98b3ac28b1ab167cc3febae6183f/linux-arm64
[build] $ ~/dev/github.com/albertsko/sbxr-worktrees/v010/tasks/build
bin/sbxr: replacing existing signature
Finished in 36.52s
/Users/albertsko/dev/github.com/albertsko/sbxr-worktrees/v010/bin/sbxr-e2e.lP9ZD9/bin/sbxr: replacing existing signature
=== RUN   TestE2E
=== RUN   TestE2E/initialize
=== RUN   TestE2E/stage5_measurements
    e2e_test.go:74: 3 off/idle pairs: median growth 611.6 MiB, range 56.6 MiB, median wake 2706 ms; target 384 MiB, hard limit 768 MiB, enforced=true
    stage5_measure_test.go:95: stage5_measurements: {"guest":{"cpus":2,"memory_mib":2048},"platform":"darwin/arm64","limit_enforced":true,"pair_count":3,"expected_pairs":3,"pairs":[{"data_state":"newly-created-host","spawn_marker_at":"2026-12-01T00:11:27.455107064+01:00","spawn_to_docker_info_ns":2663484936,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    35335.\nPages active:                                 446608.\nPages inactive:                               442857.\nPages speculative:                              3617.\nPages throttled:                                   0.\nPages wired down:                             132313.\nPages purgeable:                                 227.\n\"Translation faults\":                     3856646373.\nPages copy-on-write:                       316656154.\nPages zero filled:                        1126792401.\nPages reactivated:                         126119962.\nPages purged:                                6628525.\nFile-backed pages:                            339507.\nAnonymous pages:                              553575.\nPages stored in compressor:                   699052.\nPages occupied by compressor:                 470948.\nDecompressions:                             87256922.\nCompressions:                              101443521.\nPageins:                                    94570384.\nPageouts:                                      61867.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    10955.\nPages active:                                 466484.\nPages inactive:                               463695.\nPages speculative:                              2265.\nPages throttled:                                   0.\nPages wired down:                             132406.\nPages purgeable:                                 344.\n\"Translation faults\":                     3856819182.\nPages copy-on-write:                       316667062.\nPages zero filled:                        1126845486.\nPages reactivated:                         126119962.\nPages purged:                                6628537.\nFile-backed pages:                            324630.\nAnonymous pages:                              607814.\nPages stored in compressor:                   679270.\nPages occupied by compressor:                 455873.\nDecompressions:                             87276750.\nCompressions:                              101443521.\nPageins:                                    94586456.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n","off_bytes":18949881856,"on_bytes":19591151616,"growth_bytes":641269760,"docker_info_elapsed_ns":2846561667,"accepted_to_ready_ms":2706,"docker_info_to_idle_sample_ms":6229},{"data_state":"persistent","spawn_marker_at":"2026-12-01T00:11:37.081547853+01:00","spawn_to_docker_info_ns":2667682147,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    43100.\nPages active:                                 444383.\nPages inactive:                               454068.\nPages speculative:                              2275.\nPages throttled:                                   0.\nPages wired down:                             132281.\nPages purgeable:                                 344.\n\"Translation faults\":                     3856830205.\nPages copy-on-write:                       316667950.\nPages zero filled:                        1126847983.\nPages reactivated:                         126119962.\nPages purged:                                6628537.\nFile-backed pages:                            325199.\nAnonymous pages:                              575527.\nPages stored in compressor:                   678608.\nPages occupied by compressor:                 455571.\nDecompressions:                             87277413.\nCompressions:                              101443521.\nPageins:                                    94586474.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                     6254.\nPages active:                                 464269.\nPages inactive:                               475734.\nPages speculative:                               153.\nPages throttled:                                   0.\nPages wired down:                             132426.\nPages purgeable:                                 315.\n\"Translation faults\":                     3857012373.\nPages copy-on-write:                       316679435.\nPages zero filled:                        1126903812.\nPages reactivated:                         126119962.\nPages purged:                                6628578.\nFile-backed pages:                            322252.\nAnonymous pages:                              617904.\nPages stored in compressor:                   670854.\nPages occupied by compressor:                 452842.\nDecompressions:                             87285235.\nCompressions:                              101443521.\nPageins:                                    94588324.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n","off_bytes":19055165440,"on_bytes":19707609088,"growth_bytes":652443648,"docker_info_elapsed_ns":2748441541,"accepted_to_ready_ms":2708,"docker_info_to_idle_sample_ms":6755},{"data_state":"persistent","spawn_marker_at":"2026-12-01T00:11:47.117835033+01:00","spawn_to_docker_info_ns":2665636967,"off_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    36512.\nPages active:                                 449738.\nPages inactive:                               462850.\nPages speculative:                               268.\nPages throttled:                                   0.\nPages wired down:                             132375.\nPages purgeable:                                 373.\n\"Translation faults\":                     3857043998.\nPages copy-on-write:                       316680431.\nPages zero filled:                        1126908167.\nPages reactivated:                         126119962.\nPages purged:                                6628583.\nFile-backed pages:                            320268.\nAnonymous pages:                              592588.\nPages stored in compressor:                   665778.\nPages occupied by compressor:                 449935.\nDecompressions:                             87291286.\nCompressions:                              101443521.\nPageins:                                    94588412.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n","on_counters":"Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    12483.\nPages active:                                 470278.\nPages inactive:                               469066.\nPages speculative:                              1048.\nPages throttled:                                   0.\nPages wired down:                             132391.\nPages purgeable:                                 378.\n\"Translation faults\":                     3857212710.\nPages copy-on-write:                       316690077.\nPages zero filled:                        1126959628.\nPages reactivated:                         126120036.\nPages purged:                                6628600.\nFile-backed pages:                            308093.\nAnonymous pages:                              632299.\nPages stored in compressor:                   660608.\nPages occupied by compressor:                 446412.\nDecompressions:                             87299867.\nCompressions:                              101443842.\nPageins:                                    94589724.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n","off_bytes":19243417600,"on_bytes":19836502016,"growth_bytes":593084416,"docker_info_elapsed_ns":2752534291,"accepted_to_ready_ms":2706,"docker_info_to_idle_sample_ms":6761}],"median_growth_bytes":641269760,"growth_range_bytes":59359232,"median_accepted_to_ready_ms":2706,"target_bytes":402653184,"limit_bytes":805306368,"within_target":false,"within_limit":true,"measurement_error":false,"stage":"complete","passed":true}
--- PASS: TestE2E (30.00s)
    --- PASS: TestE2E/initialize (0.60s)
    --- PASS: TestE2E/stage5_measurements (29.40s)
PASS
ok  	github.com/albertsko/sbxr/e2e	36.292s
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-client	[no test files]
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-image-cache	[no test files]
?   	github.com/albertsko/sbxr/e2e/cmd/sbxr-e2e-registry	[no test files]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/measurement	0.195s [no tests to run]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/registry	0.238s [no tests to run]
?   	github.com/albertsko/sbxr/e2e/internal/testclient	[no test files]
testing: warning: no tests to run
PASS
ok  	github.com/albertsko/sbxr/e2e/internal/testnet	0.247s [no tests to run]
+ rm -rf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/dd16e0bc-74e5-4e8c-924a-91016d1d90d0/scratchpad/v010/dockerm.bVTbFt

Source: /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/dd16e0bc-74e5-4e8c-924a-91016d1d90d0/scratchpad/v010/measure-raw/run.jA6HPt/stage5-measurements.json
Pair 1 (newly-created-host): growth 611.56 MiB, spawn to Docker info 2.663 s, Docker info elapsed 2.847 s, accepted to ready 2706 ms
Pair 2 (persistent): growth 622.22 MiB, spawn to Docker info 2.668 s, Docker info elapsed 2.748 s, accepted to ready 2708 ms
Pair 3 (persistent): growth 565.61 MiB, spawn to Docker info 2.666 s, Docker info elapsed 2.753 s, accepted to ready 2706 ms
Median: 611.56 MiB. Range: 565.61 to 622.22 MiB (spread 56.61 MiB). 384 MiB target: FAIL. 768 MiB hard limit: PASS. Median accepted to ready: 2706 ms.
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
      "spawn_marker_at": "2026-12-01T00:11:27.455107064+01:00",
      "spawn_to_docker_info_ns": 2663484936,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    35335.\nPages active:                                 446608.\nPages inactive:                               442857.\nPages speculative:                              3617.\nPages throttled:                                   0.\nPages wired down:                             132313.\nPages purgeable:                                 227.\n\"Translation faults\":                     3856646373.\nPages copy-on-write:                       316656154.\nPages zero filled:                        1126792401.\nPages reactivated:                         126119962.\nPages purged:                                6628525.\nFile-backed pages:                            339507.\nAnonymous pages:                              553575.\nPages stored in compressor:                   699052.\nPages occupied by compressor:                 470948.\nDecompressions:                             87256922.\nCompressions:                              101443521.\nPageins:                                    94570384.\nPageouts:                                      61867.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    10955.\nPages active:                                 466484.\nPages inactive:                               463695.\nPages speculative:                              2265.\nPages throttled:                                   0.\nPages wired down:                             132406.\nPages purgeable:                                 344.\n\"Translation faults\":                     3856819182.\nPages copy-on-write:                       316667062.\nPages zero filled:                        1126845486.\nPages reactivated:                         126119962.\nPages purged:                                6628537.\nFile-backed pages:                            324630.\nAnonymous pages:                              607814.\nPages stored in compressor:                   679270.\nPages occupied by compressor:                 455873.\nDecompressions:                             87276750.\nCompressions:                              101443521.\nPageins:                                    94586456.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n",
      "off_bytes": 18949881856,
      "on_bytes": 19591151616,
      "growth_bytes": 641269760,
      "docker_info_elapsed_ns": 2846561667,
      "accepted_to_ready_ms": 2706,
      "docker_info_to_idle_sample_ms": 6229
    },
    {
      "data_state": "persistent",
      "spawn_marker_at": "2026-12-01T00:11:37.081547853+01:00",
      "spawn_to_docker_info_ns": 2667682147,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    43100.\nPages active:                                 444383.\nPages inactive:                               454068.\nPages speculative:                              2275.\nPages throttled:                                   0.\nPages wired down:                             132281.\nPages purgeable:                                 344.\n\"Translation faults\":                     3856830205.\nPages copy-on-write:                       316667950.\nPages zero filled:                        1126847983.\nPages reactivated:                         126119962.\nPages purged:                                6628537.\nFile-backed pages:                            325199.\nAnonymous pages:                              575527.\nPages stored in compressor:                   678608.\nPages occupied by compressor:                 455571.\nDecompressions:                             87277413.\nCompressions:                              101443521.\nPageins:                                    94586474.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                     6254.\nPages active:                                 464269.\nPages inactive:                               475734.\nPages speculative:                               153.\nPages throttled:                                   0.\nPages wired down:                             132426.\nPages purgeable:                                 315.\n\"Translation faults\":                     3857012373.\nPages copy-on-write:                       316679435.\nPages zero filled:                        1126903812.\nPages reactivated:                         126119962.\nPages purged:                                6628578.\nFile-backed pages:                            322252.\nAnonymous pages:                              617904.\nPages stored in compressor:                   670854.\nPages occupied by compressor:                 452842.\nDecompressions:                             87285235.\nCompressions:                              101443521.\nPageins:                                    94588324.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n",
      "off_bytes": 19055165440,
      "on_bytes": 19707609088,
      "growth_bytes": 652443648,
      "docker_info_elapsed_ns": 2748441541,
      "accepted_to_ready_ms": 2708,
      "docker_info_to_idle_sample_ms": 6755
    },
    {
      "data_state": "persistent",
      "spawn_marker_at": "2026-12-01T00:11:47.117835033+01:00",
      "spawn_to_docker_info_ns": 2665636967,
      "off_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    36512.\nPages active:                                 449738.\nPages inactive:                               462850.\nPages speculative:                               268.\nPages throttled:                                   0.\nPages wired down:                             132375.\nPages purgeable:                                 373.\n\"Translation faults\":                     3857043998.\nPages copy-on-write:                       316680431.\nPages zero filled:                        1126908167.\nPages reactivated:                         126119962.\nPages purged:                                6628583.\nFile-backed pages:                            320268.\nAnonymous pages:                              592588.\nPages stored in compressor:                   665778.\nPages occupied by compressor:                 449935.\nDecompressions:                             87291286.\nCompressions:                              101443521.\nPageins:                                    94588412.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n",
      "on_counters": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                                    12483.\nPages active:                                 470278.\nPages inactive:                               469066.\nPages speculative:                              1048.\nPages throttled:                                   0.\nPages wired down:                             132391.\nPages purgeable:                                 378.\n\"Translation faults\":                     3857212710.\nPages copy-on-write:                       316690077.\nPages zero filled:                        1126959628.\nPages reactivated:                         126120036.\nPages purged:                                6628600.\nFile-backed pages:                            308093.\nAnonymous pages:                              632299.\nPages stored in compressor:                   660608.\nPages occupied by compressor:                 446412.\nDecompressions:                             87299867.\nCompressions:                              101443842.\nPageins:                                    94589724.\nPageouts:                                      61870.\nSwapins:                                        5313.\nSwapouts:                                      24848.\n",
      "off_bytes": 19243417600,
      "on_bytes": 19836502016,
      "growth_bytes": 593084416,
      "docker_info_elapsed_ns": 2752534291,
      "accepted_to_ready_ms": 2706,
      "docker_info_to_idle_sample_ms": 6761
    }
  ],
  "median_growth_bytes": 641269760,
  "growth_range_bytes": 59359232,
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
