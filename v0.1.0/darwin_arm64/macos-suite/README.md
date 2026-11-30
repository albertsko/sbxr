# v0.1.0 macOS arm64 suite evidence

Tag `v0.1.0` at commit `c1bbe81`. Candidate: `Release candidate` run 46528851630. Archive digests are listed in that run's `record.json`.

Evidence rule: decision `0012` W3 (`docs/decisions/0012-v0.1.0-release-waivers.md`). The suite combines full physical runs on the merged component commits with targeted runs on the final code. All runs were on physical Apple Silicon (this maintainer's Mac) under the VM slot lock.

| Log | Commit | Selection | Pass | Fail | Skip |
|---|---|---|---|---|---|
| `vm-5528bf4.log` | `5528bf4` (review fixes + Go fixes merged) | full `mise run test:vm` | 41 | 0 | 0 |
| `e2e-5528bf4.log` | `5528bf4` | full `mise run test:e2e` | 87 | 0 | 0 |
| `vm-12d022c.log` | `12d022c` (image bytecode removal) | full `mise run test:vm` | 41 | 0 | 0 |
| `e2e-12d022c.log` | `12d022c` | full `mise run test:e2e` | 86 | 0 | 0 |
| `vm-9381d63-targeted.log` | `9381d63` (final code, kernel `6.18.65-sbxr.2`) | `TestKernelAcceptance`, `TestKernelLayoutRandomization`, `TestPrivateBuildAfterShellExit`, `TestVMDockerPublishedPortLifecycle`, `TestHostControlBinding` | 5 | 0 | 0 |
| `ci-9381d63.log` | `9381d63` | `mise run ci` | passed | | |

The tag commit `c1bbe81` differs from `9381d63` only in `tasks/release/check-upgrade`, a release-qualification script that is not part of any archive. On arm64, kernel `sbxr.2` differs from `sbxr.1` only in its release string. Hosted Linux amd64 VM and e2e ran in full on the final code.

No retries were used in these logs. The KASLR result (`KASLR boots=3 virtual_base_varies=false physical_base_varies=false`) is a recorded measurement, accepted in decision 0009.
