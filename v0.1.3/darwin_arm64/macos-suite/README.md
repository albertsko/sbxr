# v0.1.3 macOS arm64 suite evidence

Tag `v0.1.3` at commit `7014dd3`. Archive digests are listed in the candidate run's `record.json`.

Evidence rule: decision `0015` (`docs/decisions/0015-v0.1.3-showcase-fixes-and-waivers.md`). Decision 0012 W3 is not carried over: both suites ran in full on the release commit, one after the other. All runs were on physical Apple Silicon (this maintainer's Mac) through the shared VM slot wrapper, with a private `DOCKER_CONFIG`. The LAN address is redacted as `<lan-ip>`.

| Log | Commit | Selection | Pass | Fail | Skip |
|---|---|---|---|---|---|
| `e2e-7014dd3.log` | `7014dd3` (release commit) | full `mise run test:e2e` | 89 | 0 | 0 |
| `vm-7014dd3.log` | `7014dd3` (release commit) | full `mise run test:vm` | 45 | 0 | 0 |

Counts include subtests (`--- PASS` lines). The e2e suite has two more tests than `v0.1.2`: `TestE2E/credentials/non_root_injection` (non-root TLS through the injected CA bundle) and `TestE2E/egress_golden_path/allow_last_after_pull` (no search-domain denial after a failed pull). `TestE2E/container_trust_rotation` now also reads `/run/sbxr/ca.pem` and `ca-bundle.pem` as uid 65534 before and after rotation.

Both logs are first runs on the release commit. No retries were used. On the previous commit `f29ed05`, which has the same code, the first `test:e2e` run failed once in `buildkit_ca_secret/docker-container` with a DNS timeout while `test:vm` ran at the same time. Decision 0015 records it. The KASLR result is a recorded measurement, accepted in decision 0009.
