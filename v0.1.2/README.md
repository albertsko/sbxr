# sbxr v0.1.2 release evidence

Candidate: `Release candidate` run [47305507823](https://github.com/albertsko/sbxr/actions/runs/47305507823) on tag `v0.1.2`, commit `08c6495c7645d4d86772f202194e3f0fdfbae4c4`, signer `linux-rcodesign`.

- `record.json` SHA-256: `7a06215be7cf6a7a42105640c576327125f0de974e196b1b259e0cdb13151003`
- `candidate` artifact zip SHA-256: `b107394fefb7fa2b63caef01b9c0796a6f34385b7c64246518d99d5b89eaf185`. This equals the digest in the `assemble` job log and the artifact API.
- `sbxr_0.1.2_darwin_arm64.tar.gz`: `7ae2add81d2d8ec641452b8ffb6c24a7c24173e0337fb47d634465b903179536`
- `sbxr_0.1.2_linux_amd64.tar.gz`: `abc4b8ae64c4109fb4765b9a920f2f61e7c33e5fbbb2c3a32e0a032caff52fa1`
- `sbxr_0.1.2_linux_arm64.tar.gz`: `89ce8a18f1dc0da934553af0b9874cd5fd75c9feb4524e20f0c46c8f3b9a7e70`

Waivers that apply: [decision 0014](https://github.com/albertsko/sbxr/blob/main/docs/decisions/0014-v0.1.2-helper-parents-and-waivers.md), which carries 0012 W1, W2, W6, W7 and W8.

Redaction: the maintainer's private LAN address is replaced with `<lan-ip>` in the physical logs. Nothing else was changed. Disposable credential tokens were written straight to mode-0600 files and never printed.

## Receipts

| Target | Gate | Evidence | Result |
|---|---|---|---|
| `darwin_arm64` | `physical-boot` | `darwin_arm64/physical-boot.md` | pass. Exact documented steps. Cold `docker info` 6.958 s, `hello-world` exit 0. Archive from `gh run download` (W8). |
| `darwin_arm64` | `brew-upgrade` | `hosted/rc-inspect.log` | Cold Homebrew upgrade from the `v0.1.1` candidate (run 47211398197, `f967a272…`). libkrun CDHash and byte comparison, formula test, and the `keychain_helper` doctor check on a `0775` `admin` Cellar. |
| `darwin_arm64` | `helper-identity` | `hosted/rc-inspect.log`, `hosted/rc-keychain___isolated_keychain_lifecycle_and_helper_identity.log` | Helper digest equals the `mise.toml` pin after install, upgrade and relocation. Isolated hosted keychain tests, including the new helper parent tests. |
| `darwin_arm64` | `quickstart` | `darwin_arm64/quickstart.md` | pass. `TestQuickstart` 33.24 s. |
| `darwin_arm64` | `macos-suite` | `darwin_arm64/macos-suite/README.md` | pass. Full physical `test:vm` (45) and `test:e2e` (87) on the release commit. |
| `darwin_arm64` | `measurement` | `darwin_arm64/measurement.md` | pass under 0012 W1 and W2, carried by 0014. See the note below. |
| `linux_amd64` | `kvm-boot` | `hosted/rc-linux-quickstart.log` | The unmodified archive daemon boots a cold VM on hosted KVM and runs `docker info` and a real workload, then cleans up. |
| `linux_amd64` | `quickstart` | `hosted/rc-linux-quickstart.log` | `mise run test:quickstart` on the exact archive |
| `linux_amd64` | `linux-suite` | `hosted/main-08c6495-vm.log`, `hosted/main-08c6495-e2e-{prepare,suite,helpers}.log`, `hosted/rc-check___check.log` | Full hosted KVM VM (45 passes) and e2e (87 passes over two shards) on the tag commit. |
| `linux_amd64` | `reproducibility` | `linux_amd64/reproducibility/` | Two independent native builds per guest architecture with identical member digests. Comparison reports are named by archive digest. |
| `linux_arm64` | `static` | `hosted/rc-check___check.log`, `hosted/rc-assemble.log` | cross-compile, lint and archive layout, ABI, payload and checksum checks. **Runtime is deferred until after Stage 6.** |

### Notes

- **Candidate integrity:** the assembly step summary is visible only to signed-in users. Instead, the downloaded `candidate` zip was hashed and compared with the upload digest in the `assemble` log and the artifact API, and its files were compared with the `gh run download` copy.
- **Pre-tag rehearsal:** branch run 47294034447 on `08c6495` passed after one rerun. Its first `inspect` attempt compared a `0.0.1-rc` rehearsal build with the installed `0.1.1` keg, which Homebrew does not upgrade. The rerun cleared the previous-candidate variables, so `inspect` installed and upgraded the same rehearsal archive. Its first `linux-quickstart` attempt failed at the `preview` step (`incorrect or mutating preview`), the same intermittent failure as candidate run 46484606818. The rerun passed, and the tagged run passed on its first attempt.
- **Measurement:**
  - **Growth:** median 502.02 MiB over three pairs (559.06, 479.03, 502.02 MiB), with a range of 479.03 to 559.06 MiB. This passes the waived 768 MiB limit and the `PROMPT.md` limit of 576 MiB. It misses the 384 MiB target.
  - **Conditions:** the host was not quiet-qualified (W2).
  - **Boot:** median accepted to ready 2703 ms.
