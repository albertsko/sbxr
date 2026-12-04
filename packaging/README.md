# Release packaging

GoReleaser builds three archives with the same install layout:

```text
bin/sbxr
libexec/sbxr/
```

The release runner uses `rcodesign` to add an ad-hoc signature and `packaging/entitlements.plist` to the Darwin daemon before GoReleaser creates archives and checksums.

The macOS keychain helper is a separately versioned artifact under `packaging/keychain-helper/`. Its version, protocol, and final signed digest are pinned in `mise.toml`. `tasks/keychain-helper` verifies and copies those exact bytes into development and release layouts. Routine sbxr builds and releases never rebuild, re-sign, or resolve the helper through `PATH`.

If the Linux `rcodesign` candidate fails the Apple Silicon gate, attribute the failure first.
A native fallback requires owner approval after a focused signing repair proves infeasible.
It creates a new candidate. Rerun all digest-bound gates. The native signer uses:

```sh
codesign --force --sign - --entitlements packaging/entitlements.plist <binary>
codesign --verify --strict <binary>
```

Sign after the final Go build and before archive checksums. Never replace a binary inside an archive after checksums exist.

## Homebrew and Linux installation

### libkrun loading and Darwin bundle

The [firmware lookup patch](../patches/libkrun/0001-disable-implicit-libkrunfw-lookup.patch) disables libkrun's
implicit bare-name libkrunfw lookup by initializing `KRUNFW` to `None`.
Otherwise `krun_create_ctx` searches loader paths before the caller can select an external kernel,
allowing a matching library's constructors to run inside `sbxr __vm`.
The C API and ABI remain unchanged. External-kernel boot uses `krun_set_kernel`.
Boot without an external kernel fails with `-ENOENT` and `Couldn't find or load libkrunfw`.
The canary checks in `scripts/libkrun/check.sh` verify that context creation and boot do not load firmware
from the current directory, the libkrun directory, or loader search paths.

Darwin arm64 uses an `MH_BUNDLE` named `libkrun.1.dylib`, loaded by absolute path with `purego.Dlopen`.
Linux keeps its shared library and SONAME.
The Darwin build links the pinned static library with `clang -bundle`, exports `krun_*`, and signs it ad hoc.
The bundle has no `LC_ID_DYLIB` or `LC_RPATH` and uses only approved absolute system dependencies.
Homebrew inspects bundles even with a `.dylib` suffix, but has no install ID, rpath, or dependency to relocate here.
This preserves the pinned bytes and signature through archive extraction and Homebrew installation.
Install and upgrade checks compare both bytes and CDHash against the input archive.

Install the published macOS arm64 formula with `brew install albertsko/tap/sbxr`. Candidate assembly uses `mise run release:formula VERSION DARWIN_SHA256` to render this formula once. Before publication, `mise run release:check-upgrade OLD_VERSION OLD_ARCHIVE OLD_SHA NEW_VERSION NEW_ARCHIVE NEW_SHA` tests both kegs against their archives and the helper pin in a temporary local tap. It then sets the Cellar to the standard Homebrew mode `0775` with group `admin` and requires the `keychain_helper` check of `sbxr doctor` to pass on the new keg. It requires disposable macOS, `SBXR_DISPOSABLE_BREW=1`, a writable Homebrew prefix and no existing `sbxr` keg. Never use it against a person's active installation.

Pass `previous_run` and `previous_sha` on manual dispatch, or use existing `SBXR_PREVIOUS_CANDIDATE_RUN` and `SBXR_PREVIOUS_DARWIN_SHA256` repository variables. Both identify an actual older archive. Without either value, a branch run rehearses two keg versions using the current archive. This checks installer behavior, not compatibility with a previous release. A tagged run fails without an actual previous candidate.

On Linux, select the archive matching the installed OS architecture. Verify its SHA-256 against the trusted candidate record, then extract under a new, user-owned prefix and add its `bin` directory to `PATH`. The user must already have read/write access to `/dev/kvm`. The installer does not change privileges.

## Publish a release

The read-only `Release candidate` workflow assembles once on Linux and verifies archive members against the final binaries
and staged payloads. It stores the archives, checksums, formula and `record.json` as one `candidate` artifact.
A manual branch run produces an engineering snapshot, not a promotable release.
Boot gates use the downloaded archives, not files rebuilt from the same commit.

1. In `albertsko/sbxr`, configure the `release-promotion` GitHub environment with a required independent reviewer, prevention of self-review, and deployment limited to release tags (`v*`). Restrict creation, movement and deletion of these tags to release maintainers. The workflow needs `actions: read` and `contents: write` only for promotion. Do not grant the tap key to other jobs.
2. Create an SSH deploy key dedicated to `albertsko/homebrew-tap`. Add the public key as a **write-enabled deploy key** there, ensure it may push to `main`, and save the private key (including newlines) as the `TAP_DEPLOY_KEY` **environment secret** in `sbxr`. No PAT is needed. The tap must be public.
3. Before pushing the tag, set repository variables `SBXR_PREVIOUS_CANDIDATE_RUN` and `SBXR_PREVIOUS_DARWIN_SHA256` to an actual older candidate and its trusted Darwin archive digest. Even the first release needs a distinct, earlier engineering build for the upgrade check.
4. From the reviewed commit, run `git tag -a v1.2.3 -m "Release notes here."` and `git push origin refs/tags/v1.2.3`, substituting the intended tag and notes. Wait for the **push-triggered** `Release candidate` run to succeed. Never move a tag to fix a failed release.
5. Download that run's `candidate` artifact with `gh run download RUN_ID -n candidate -D candidate`. Compare `shasum -a 256 candidate/record.json` with the digest in the assembly job summary, then check the run, tag, commit, signer, archive hashes and formula hash. Gather and retain the digest-bound evidence below. Do not rebuild or re-sign the approved candidate.
6. Dispatch `.github/workflows/release.yml` at the same tag, for example `gh workflow run release.yml --ref v1.2.3 -f run=RUN_ID -f record_sha256=APPROVED_SHA -F receipts=@receipts.json`. The workflow must be registered on the default branch. The environment reviewer inspects the tag's workflow and promotion code, all inputs and the underlying evidence before approval.
7. Check both jobs. Promotion publishes the three archives, `checksums.txt`, `record.json` and `sbxr.rb` as the latest release with the tag notes, commits that exact formula to `Formula/sbxr.rb` on tap `main`, and checks public downloads. The read-only `macos-latest` job installs from the real tap, checks the installed files, libkrun CDHash, version and the `keychain_helper` doctor check, then uninstalls and untaps. This is not a physical boot receipt.
8. If interrupted, rerun with the same tag, run, record digest and receipts. Identical published bytes are accepted. Conflicting release assets or an altered formula block promotion. Do not overwrite public bytes or downgrade the tap. Investigate failures and, if different bytes are needed, qualify a new tag.

### Required first-release receipts

For every gate in [check-receipts.py](check-receipts.py), supply an object in `receipts.json` like the following partial example:

```json
{
  "darwin_arm64": {
    "physical-boot": {
      "archive_sha256": "<64 hex characters>",
      "result": "pass",
      "evidence": "https://example.invalid/replace-with-immutable-evidence",
      "evidence_sha256": "<SHA-256 of the reviewed evidence>"
    }
  }
}
```

`archive_sha256` is the lowercase digest of that target's archive in `record.json`. `evidence` is an HTTPS link to immutable evidence bytes, and `evidence_sha256` is their lowercase SHA-256. For multiple logs, link and hash a retained report with their immutable locations and digests. Reviewers download and hash the evidence, confirm that it names the candidate run, commit and archive, and inspect the results. The validator checks the fields, not the truth of an external report. A missing gate fails closed.

Qualify code changes on physical macOS arm64 first, then hosted Linux amd64 after an authorized push.
For release candidates, hosted exact-archive checks run at assembly.
Collect the physical Apple Silicon boot receipt for the same Darwin archive digest.
Both hosted and physical receipts are required before promotion, in either order.

For the `reproducibility` receipt, require both native matrix jobs from this candidate run to pass. Retain the `reproducibility-amd64` and `reproducibility-arm64` artifacts, including both build logs and the comparison report named `<archive_sha256>.txt` for every archive. Link and hash this evidence before promotion.

| Target         | Gate              | Evidence required for `pass`                                                                                                                                                                                                                                                                                                                                            |
| -------------- | ----------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `darwin_arm64` | `physical-boot`   | Physical Apple Silicon, exact archive, installed executable/dylib/helper hashes, signature, entitlement, loader and quarantine state. Show isolated production init/doctor, cold `docker info`, a real container, shutdown and cleanup. Distinguish any approved quarantine exception from normal launch.                                                               |
| `darwin_arm64` | `brew-upgrade`    | Disposable hosted Homebrew: install named previous archive/keg, cold upgrade to this archive, remove old keg, restart daemon. Record both archive digests, byte comparisons, libkrun CDHash, relocation and formula test. Not a bootstrap rehearsal.                                                                                                                    |
| `darwin_arm64` | `helper-identity` | Final signed helper equals the central pin in staging, archive, install, relocation and upgrade. Include isolated hosted native keychain tests for retained access and no-UI denial on locked/approval-required items. Never use a login keychain.                                                                                                                      |
| `darwin_arm64` | `quickstart`      | Exact downloaded archive executes all required documented steps on physical Apple Silicon with isolated service, file CA/credential, real fixtures, denial/allow assertions and clean teardown.                                                                                                                                                                         |
| `darwin_arm64` | `macos-suite`     | Passing CI plus real physical VM/e2e logs for supported Docker, security, lifecycle and root upgrade with populated data and edited/deleted `/etc`. Record selections and counts, no unexpected skips or retries.                                                                                                                                                       |
| `darwin_arm64` | `measurement`     | Physical host (quiet-host qualification waived for `v0.1.0` to `v0.1.3` by decisions 0012 W2, 0013, 0014 and 0015), matched image/harness provenance, raw counters and at least three paired off/on samples. Report median growth strictly below 768 MiB (decisions 0012 W1, 0013 and 0014), range, 384 MiB target verdict and cold boot timing. Retain failed samples. |
| `linux_amd64`  | `kvm-boot`        | Hosted runner with working `/dev/kvm`: extract this archive, start its unmodified daemon and run a cold VM, `docker info` and real workload, then clean up.                                                                                                                                                                                                             |
| `linux_amd64`  | `quickstart`      | Hosted KVM transcript of `mise run test:quickstart` on this archive and SHA. All required documented steps including denial, dry-run, allow/retry and cleanup pass.                                                                                                                                                                                                     |
| `linux_amd64`  | `linux-suite`     | Passing CI and real hosted KVM VM/e2e logs covering supported Docker, security, lifecycle and populated root upgrade. Record selections and counts, no unexpected skips or retries.                                                                                                                                                                                     |
| `linux_amd64`  | `reproducibility` | Independent image builds from identical pinned inputs for both guest architectures. Record input keys, manifest and output comparisons against the images shipped. Keep both build logs.                                                                                                                                                                                |
| `linux_arm64`  | `static`          | Cross-compile/lint and archive layout, ABI, payload and checksum checks of the exact Linux arm64 archive. Explicitly state **runtime deferred until after Stage 6**. Supply only `static`, not a VM, e2e or quickstart pass.                                                                                                                                            |
