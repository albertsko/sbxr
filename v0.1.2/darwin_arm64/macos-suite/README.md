# v0.1.2 macOS arm64 suite evidence

Tag `v0.1.2` at commit `08c6495`. Archive digests are listed in the candidate run's `record.json`.

Evidence rule: decision `0014` (`docs/decisions/0014-v0.1.2-helper-parents-and-waivers.md`). Decision 0012 W3 is not carried over: both suites ran in full on the release commit. All runs were on physical Apple Silicon (this maintainer's Mac) through the shared VM slot wrapper, with a private `DOCKER_CONFIG`. The LAN address is redacted as `<lan-ip>`.

| Log | Commit | Selection | Pass | Fail | Skip |
|---|---|---|---|---|---|
| `vm-08c6495.log` | `08c6495` (release commit) | full `mise run test:vm` | 45 | 0 | 0 |
| `e2e-08c6495.log` | `08c6495` (release commit) | full `mise run test:e2e` | 87 | 0 | 0 |

Counts include subtests (`--- PASS` lines). Both suites ran exactly the same tests as the `v0.1.1` runs on `a56abc7`.

The new helper tests (`TestTrustedParentDirectory`, `TestHasExtendedACL` and `TestValidateHelperGroupWritableParent`) are unit tests. They passed in `mise run ci` on this Mac and in the hosted `macOS keychain` job (`isolated keychain lifecycle and helper identity`) on `08c6495`, not in these suites. On the hosted runner the admin-group case ran on disk, without the "not an admin member" log line.

No retries were used in these logs. The KASLR result (`KASLR boots=3 virtual_base_varies=false physical_base_varies=false`) is a recorded measurement, accepted in decision 0009.
