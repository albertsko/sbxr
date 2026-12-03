# v0.1.1 macOS arm64 suite evidence

Tag `v0.1.1` at commit `a56abc7`. Archive digests are listed in the candidate run's `record.json`.

Evidence rule: decision `0013` (`docs/decisions/0013-v0.1.1-release-waivers.md`). Decision 0012 W3 is not carried over: both suites ran in full on the release commit. All runs were on physical Apple Silicon (this maintainer's Mac) through the shared VM slot wrapper, with a private `DOCKER_CONFIG`. The LAN address is redacted as `<lan-ip>`.

| Log | Commit | Selection | Pass | Fail | Skip |
|---|---|---|---|---|---|
| `vm-a56abc7.log` | `a56abc7` (release commit) | full `mise run test:vm` | 45 | 0 | 0 |
| `e2e-a56abc7.log` | `a56abc7` (release commit) | full `mise run test:e2e` | 87 | 0 | 0 |

Counts include subtests (`--- PASS` lines). Compared with the `v0.1.0` full runs on `12d022c`, the VM suite adds `TestDockerRelayRequestReset` and `TestKernelLayoutRandomization`, and the e2e suite adds `TestContendedHTTPSLeaseHonorsDeadline`. No test from the `v0.1.0` runs is missing.

No retries were used in these logs. The KASLR result (`KASLR boots=3 virtual_base_varies=false physical_base_varies=false`) is a recorded measurement, accepted in decision 0009.
