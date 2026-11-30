# sbxr v0.1.0 release evidence

Candidate: `Release candidate` run [46528851630](https://github.com/albertsko/sbxr/actions/runs/46528851630) on tag `v0.1.0`, commit `c1bbe81fe4ed0cf10758733e0c73b6ff5d188b8c`, signer `linux-rcodesign`.

- `record.json` SHA-256: `d1f699b966cdce372afd7635d2ee7e2dbd66ec4bba9b74a729824731e9270621`
- `sbxr_0.1.0_darwin_arm64.tar.gz`: `149bbe3d03791c461eda71418d28954df2161f9e1fe35276effca4f6fa72958f`
- `sbxr_0.1.0_linux_amd64.tar.gz`: `88a8cc8ff80a6a07ff14fb5d1b73cd51563e62022e3d8fdc717050b259d40feb`
- `sbxr_0.1.0_linux_arm64.tar.gz`: `614ba036023bb31dfa48c32df7b0a8ce779441c0b1117406b763312c1c9b5691`

Waivers that apply: [decision 0012](https://github.com/albertsko/sbxr/blob/main/docs/decisions/0012-v0.1.0-release-waivers.md).

Redaction: the maintainer's private LAN address is replaced with `<lan-ip>` in the physical logs. Nothing else was changed. Disposable credential tokens were written straight to mode-0600 files and never printed.

## Receipts

| Target | Gate | Evidence | Result |
|---|---|---|---|
| `darwin_arm64` | `physical-boot` | `darwin_arm64/physical-boot.md` | pass. See the note below. |
| `darwin_arm64` | `brew-upgrade` | `hosted/rc-inspect.log` | Cold Homebrew upgrade from candidate run 46519550589 (`335d181a…`), libkrun CDHash and byte comparison, formula test. |
| `darwin_arm64` | `helper-identity` | `hosted/rc-inspect.log`, `hosted/rc-keychain___isolated_keychain_lifecycle_and_helper_identity.log` | Helper digest equals the `mise.toml` pin after install, upgrade and relocation. Isolated hosted keychain tests. |
| `darwin_arm64` | `quickstart` | `darwin_arm64/quickstart.md` | pass. All 15 documented steps, 41.06 s. |
| `darwin_arm64` | `macos-suite` | `darwin_arm64/macos-suite/README.md` | pass under 0012 W3 |
| `darwin_arm64` | `measurement` | `darwin_arm64/measurement.md` | pass under 0012 W1 and W2. See the note below. |
| `linux_amd64` | `kvm-boot` | `hosted/rc-linux-quickstart.log` | The unmodified archive daemon boots a cold VM on hosted KVM and runs `docker info` and a real workload, then cleans up. |
| `linux_amd64` | `quickstart` | `hosted/rc-linux-quickstart.log` | `mise run test:quickstart` on the exact archive |
| `linux_amd64` | `linux-suite` | `hosted/main-c1bbe81-vm.log`, `hosted/main-c1bbe81-e2e.log`, `hosted/rc-check___check.log` | full hosted KVM VM and e2e on the tag commit |
| `linux_amd64` | `reproducibility` | `linux_amd64/reproducibility/` | two independent native builds per guest architecture. Comparison reports are named by archive digest. |
| `linux_arm64` | `static` | `hosted/rc-check___check.log`, `hosted/rc-assemble.log` | cross-compile, lint and archive layout, ABI, payload and checksum checks. **Runtime is deferred until after Stage 6.** |

### Notes

- **Physical boot:** the first attempt followed the written procedure and failed before boot. The procedure added the credential before the host existed (`exit 66`). The archive itself boots: with the credential added after host creation, cold `docker info` took 7.815 s and `hello-world` exited 0. The procedure is fixed on `main`. Per 0012 W8, the archive came from `gh run download` and had no quarantine attribute.
- **Measurement:**
  - **Growth:** median 611.56 MiB over three pairs (611.56, 622.22, 565.61 MiB), with a range of 565.61 to 622.22 MiB. This passes the waived 768 MiB limit (0012 W1). It would **fail** the `PROMPT.md` limit of 576 MiB, and it misses the 384 MiB target.
  - **Conditions:** the host was not quiet-qualified (W2). The earlier quiet G1 measurement gave 483.3 MiB.
  - **Boot:** the first cold `docker info` took 2.847 s.
