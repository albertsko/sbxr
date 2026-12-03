# sbxr v0.1.1 release evidence

Candidate: `Release candidate` run [47211398197](https://github.com/albertsko/sbxr/actions/runs/47211398197) on tag `v0.1.1`, commit `a56abc7aab5640416ee26abde75d782dbc2eb4e8`, signer `linux-rcodesign`.

- `record.json` SHA-256: `f5df737205297f2d0d42074ea08c2340454f18912f713b8fcb05d7116400d3c3`
- `candidate` artifact zip SHA-256: `3602b509a263fd8f28dd53bc81cdec85e3236e4e83cd6bd880dc8c8110e666a3`. This equals the digest in the `assemble` job log.
- `sbxr_0.1.1_darwin_arm64.tar.gz`: `f967a27283138eb73ce4f24cb8418aaeb0ccd4db161b18fabddee11adda097e6`
- `sbxr_0.1.1_linux_amd64.tar.gz`: `3102a639e6f6a1985d72c0e0012fe70bdc02d3d29c438d452f37b11bdcfc52f2`
- `sbxr_0.1.1_linux_arm64.tar.gz`: `fd9966efdcc73bd96d98487b9a6eb8193101b62ce011db69d79baca9d2e59ec7`

Waivers that apply: [decision 0013](https://github.com/albertsko/sbxr/blob/main/docs/decisions/0013-v0.1.1-release-waivers.md), which carries 0012 W1, W2, W6, W7 and W8.

Redaction: the maintainer's private LAN address is replaced with `<lan-ip>` in the physical logs. Nothing else was changed. Disposable credential tokens were written straight to mode-0600 files and never printed.

## Receipts

| Target | Gate | Evidence | Result |
|---|---|---|---|
| `darwin_arm64` | `physical-boot` | `darwin_arm64/physical-boot.md` | pass. Exact documented steps. Cold `docker info` 8.162 s, `hello-world` exit 0. Archive from `gh run download` (W8). |
| `darwin_arm64` | `brew-upgrade` | `hosted/rc-inspect.log` | Cold Homebrew upgrade from the `v0.1.0` candidate (run 46528851630, `149bbe3d…`). libkrun CDHash and byte comparison, formula test. |
| `darwin_arm64` | `helper-identity` | `hosted/rc-inspect.log`, `hosted/rc-keychain___isolated_keychain_lifecycle_and_helper_identity.log` | Helper digest equals the `mise.toml` pin after install, upgrade and relocation. Isolated hosted keychain tests. |
| `darwin_arm64` | `quickstart` | `darwin_arm64/quickstart.md` | pass. `TestQuickstart` 37.07 s. |
| `darwin_arm64` | `macos-suite` | `darwin_arm64/macos-suite/README.md` | pass. Full physical `test:vm` (45) and `test:e2e` (87) on the release commit. |
| `darwin_arm64` | `measurement` | `darwin_arm64/measurement.md` | pass under 0012 W1 and W2, carried by 0013. See the note below. |
| `linux_amd64` | `kvm-boot` | `hosted/rc-linux-quickstart.log` | The unmodified archive daemon boots a cold VM on hosted KVM and runs `docker info` and a real workload, then cleans up. |
| `linux_amd64` | `quickstart` | `hosted/rc-linux-quickstart.log` | `mise run test:quickstart` on the exact archive |
| `linux_amd64` | `linux-suite` | `hosted/main-a56abc7-vm.log`, `hosted/main-a56abc7-e2e-{prepare,suite,helpers}.log`, `hosted/rc-check___check.log` | Full hosted KVM VM (45 passes) and e2e (87 passes over two shards) on the tag commit. |
| `linux_amd64` | `reproducibility` | `linux_amd64/reproducibility/` | Two independent native builds per guest architecture with identical member digests. Comparison reports are named by archive digest. |
| `linux_arm64` | `static` | `hosted/rc-check___check.log`, `hosted/rc-assemble.log` | cross-compile, lint and archive layout, ABI, payload and checksum checks. **Runtime is deferred until after Stage 6.** |

### Notes

- **Candidate integrity:** the assembly step summary is visible only to signed-in users. Instead, the downloaded `candidate` zip was hashed and compared with the upload digest in the `assemble` log, and its files were compared with the `gh run download` copy.
- **Measurement:**
  - **Growth:** median 482.95 MiB over three pairs (562.86, 482.95, 416.78 MiB), with a range of 416.78 to 562.86 MiB. This passes the waived 768 MiB limit and the `PROMPT.md` limit of 576 MiB. It misses the 384 MiB target.
  - **Conditions:** the host was not quiet-qualified (W2).
  - **Boot:** median accepted to ready 2704 ms.
