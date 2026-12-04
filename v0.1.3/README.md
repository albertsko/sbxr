# sbxr v0.1.3 release evidence

Candidate: `Release candidate` run [47340094158](https://github.com/albertsko/sbxr/actions/runs/47340094158) on tag `v0.1.3`, commit `7014dd34e6aaf76479aee4dfe5d339db63d07526`, signer `linux-rcodesign`.

- `record.json` SHA-256: `28b4b3e282ee2038e74b899c44bfb256c73453e6883b8c38267689baf21b7bd5`
- `candidate` artifact zip SHA-256: `2889b8d3d750e2b622cbe31d7099cd2475aa262f37334de253a8b570d3b429d3`. This equals the digest in the `assemble` job log and the artifact API.
- `sbxr_0.1.3_darwin_arm64.tar.gz`: `e6bf0c87ba70ad26effe28a910eaa6a8873b24776f1ff9b90ea49b617d31cd58`
- `sbxr_0.1.3_linux_amd64.tar.gz`: `4a7ceddbf939d74a7e41997946b1adb03f5fdda38de8bd1c7eb7a209d8648a8e`
- `sbxr_0.1.3_linux_arm64.tar.gz`: `0ddecfa59b2fc70442f6dfda179172549c34132e2c9bf92920ac9b97cd81cb4e`

Waivers that apply: [decision 0015](https://github.com/albertsko/sbxr/blob/main/docs/decisions/0015-v0.1.3-showcase-fixes-and-waivers.md), which carries 0012 W1, W2, W6, W7 and W8.

Redaction: the maintainer's private LAN address is replaced with `<lan-ip>` in the physical logs. Nothing else was changed. Disposable credential tokens were written straight to mode-0600 files and never printed.

## Receipts

| Target | Gate | Evidence | Result |
|---|---|---|---|
| `darwin_arm64` | `physical-boot` | `darwin_arm64/physical-boot.md` | pass. Exact documented steps, including `cred add` with `Bearer {secret}`. Cold `docker info` 7.870 s, `hello-world` exit 0. Archive from `gh run download` (W8). |
| `darwin_arm64` | `brew-upgrade` | `hosted/rc-inspect.log` | Cold Homebrew upgrade from the `v0.1.2` candidate (run 47305507823, `7ae2add8…`). libkrun CDHash and byte comparison, formula test, and the `keychain_helper` doctor check on a `0775` `admin` Cellar. |
| `darwin_arm64` | `helper-identity` | `hosted/rc-inspect.log`, `hosted/rc-keychain___isolated_keychain_lifecycle_and_helper_identity.log` | Helper digest equals the `mise.toml` pin after install, upgrade and relocation. Isolated hosted keychain tests. |
| `darwin_arm64` | `quickstart` | `darwin_arm64/quickstart.md` | pass. `TestQuickstart` 36.28 s, including the new `{secret}` header-shape check and the exact `--last` preview check. |
| `darwin_arm64` | `macos-suite` | `darwin_arm64/macos-suite/README.md` | pass. Full physical `test:e2e` (89) and `test:vm` (45) on the release commit, first runs, one at a time. |
| `darwin_arm64` | `measurement` | `darwin_arm64/measurement.md` | pass under 0012 W1 and W2, carried by 0015. See the note below. |
| `linux_amd64` | `kvm-boot` | `hosted/rc-linux-quickstart.log` | The unmodified archive daemon boots a cold VM on hosted KVM and runs `docker info` and a real workload, then cleans up. |
| `linux_amd64` | `quickstart` | `hosted/rc-linux-quickstart.log` | `mise run test:quickstart` on the exact archive |
| `linux_amd64` | `linux-suite` | `hosted/main-7014dd3-vm.log`, `hosted/main-7014dd3-e2e-{prepare,suite,helpers}.log`, `hosted/rc-check___check.log` | Full hosted KVM VM (45 passes) and e2e (89 passes over two shards) on the tag commit. |
| `linux_amd64` | `reproducibility` | `linux_amd64/reproducibility/` | Two independent native builds per guest architecture with identical member digests, including the changed guest image. Comparison reports are named by archive digest. |
| `linux_arm64` | `static` | `hosted/rc-check___check.log`, `hosted/rc-assemble.log` | cross-compile, lint and archive layout, ABI, payload and checksum checks. **Runtime is deferred until after Stage 6.** |

### Notes

- **Candidate integrity:** the assembly step summary is visible only to signed-in users. Instead, the `candidate` zip from the artifact API was hashed and compared with the upload digest in the `assemble` log and the artifact API. Its files were compared byte for byte with the `gh run download` copy, and the physical receipts used that same archive.
- **Pre-tag rehearsal:** branch run 47324222333 on `f29ed05` passed on its first attempt, including `linux-quickstart` and reproducibility. The previous-candidate variables were cleared for that run and restored before the tag. `7014dd3` differs from `f29ed05` only in documentation.
- **Physical retry before the tag:** on `f29ed05`, the first physical `test:e2e` run failed once in `buildkit_ca_secret/docker-container` with a DNS timeout while `test:vm` ran at the same time. Its rerun passed. Decision 0015 records it. The release commit logs here are first runs.
- **Measurement:**
  - **Growth:** median 591.88 MiB over three pairs (708.38, 522.45, 591.88 MiB), with a range of 522.45 to 708.38 MiB. This passes the waived 768 MiB limit (W1). It is above the original `PROMPT.md` limit of 576 MiB, as `v0.1.0` was (611.56 MiB), and misses the 384 MiB target. `v0.1.1` and `v0.1.2` measured 482.95 and 502.02 MiB. This release changes no memory-related code.
  - **Conditions:** the host was not quiet-qualified (W2).
  - **Boot:** median accepted to ready 2706 ms.
