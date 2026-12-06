# Release packaging

GoReleaser builds three archives with the same install layout:

Archives contain the host binary, libkrun, host initramfs, licenses/notices and the Darwin helper.
The kernel and root disk live in a separate digest-pinned guest OCI index, not the host archive.
Sources use a second manifest bound to that index. See [guest delivery](../docs/guest-delivery.md).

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
On native glibc Linux, [`check-context.sh`](../scripts/libkrun/check-context.sh) creates and frees a context
under `LD_DEBUG=libs` and rejects any bare-name `libkrunfw.so.5` lookup, even when firmware is not installed.
[`libkrun-verify-linux.sh`](../scripts/ci/libkrun-verify-linux.sh) runs this check inside the glibc-floor container,
after [`check.sh`](../scripts/libkrun/check.sh) checks the native archive's ELF.
See [the libkrun build instructions](../scripts/libkrun/README.md) for the Linux host requirement.

Darwin arm64 uses an `MH_BUNDLE` named `libkrun.1.dylib`, loaded by absolute path with `purego.Dlopen`.
Linux keeps its shared library and SONAME.
The Darwin build links the pinned static library with `clang -bundle`, exports `krun_*`, and signs it ad hoc.
The bundle has no `LC_ID_DYLIB` or `LC_RPATH` and uses only approved absolute system dependencies.
Homebrew inspects bundles even with a `.dylib` suffix, but has no install ID, rpath, or dependency to relocate here.
This preserves the pinned bytes and signature through archive extraction and Homebrew installation.
Install and upgrade checks compare both bytes and CDHash against the input archive.

Install the published macOS arm64 formula with `brew install albertsko/tap/sbxr`.
Candidate assembly uses `mise run release:formula VERSION DARWIN_SHA256` to render the formula once.
Before publication, `mise run release:check-upgrade NEW_VERSION NEW_ARCHIVE NEW_SHA` tests both kegs
against their archives and the helper pin in a temporary local tap.
It sets the Cellar to the standard Homebrew mode `0775` with group `admin` and requires the
`keychain_helper` check of `sbxr doctor` to pass on the new keg.
It requires disposable macOS, `SBXR_DISPOSABLE_BREW=1`, a writable Homebrew prefix and no existing `sbxr` keg.
Never use it against a person's active installation.

The upgrade task downloads the latest public release selected by `gh release view --json tagName`.
It fails if there is no previous release or if the selected release has the candidate version.

On Linux, select the archive matching the installed OS architecture. Verify its SHA-256 against the trusted candidate record, then extract under a new, user-owned prefix and add its `bin` directory to `PATH`. The user must already have read/write access to `/dev/kvm`. The installer does not change privileges.

## Publish a release

The [release workflow](../.github/workflows/release.yml) builds payloads on native Linux amd64 and arm64,
then assembles and signs once on Linux. It validates archives against the final binaries and staged payloads.
The archives, checksums, formula and `record.json` form one `candidate` artifact.
Hosted Darwin inspection and Homebrew upgrade, and Linux quickstart, test those exact bytes.
Manual dispatch is a dry run and never publishes, even when dispatched on a tag.

1. Configure the `release` GitHub environment with an independent required reviewer, prevention of self-review,
   and deployment limited to release tags (`v*`). Restrict creation, movement and deletion of tags to maintainers.
   Only `publish` receives `contents: write`.
2. Give the public `albertsko/homebrew-tap` repository a write-enabled SSH deploy key allowed to push `main`.
   Save the private key as `TAP_DEPLOY_KEY` in the `release-promotion` environment, not as a repository secret.
3. Create and push an annotated tag from the reviewed commit when authorized.
   The tag message supplies the release notes. Never move a tag to repair a failed release.
4. While the `publish` job waits for approval, run
   `mise exec -- scripts/ci/verify-release-local.sh RUN_ID` on physical Apple Silicon.
   The script downloads the candidate, validates it and runs the exact Darwin archive through quickstart.
   Review its success message, the assembly record digest, hosted checks and the tagged workflow before approval.
5. Approve the `release-promotion` environment. Publication verifies candidate provenance and all existing assets,
   publishes sources before the guest, verifies anonymous digest reads, promotes `compat-1`,
   publishes the checked host assets, then updates the tap.
   The `install` job checks public Homebrew installation, bytes, CDHash, version and helper integrity.
6. If interrupted, rerun failed jobs in the same run without rebuilding the candidate.
   Matching public bytes are accepted. Conflicting assets, extra assets, draft releases or tap drift fail closed.
   Qualify a new tag if different bytes are required.

The protected environment and local verification replace the hand-copied receipt document.
Image metadata is checked by `scripts/ci/image-metadata-test.sh` on native Linux with rootful Docker.
Linux arm64 archive layout, ABI, payload and checksums are checked. **Linux arm64 runtime remains deferred.**

First publication may stop with a private GHCR package. Make `albertsko/sbxr-guest` public in package settings,
then resume failed jobs with the same approved candidate. Do not rebuild or retag to repair visibility.
Before approval, retain a successful tini/libc relinking demonstration with the source and boot evidence.
Keep old binary/source assets and digest manifests available. See [CONTRIBUTING.md](../CONTRIBUTING.md#releases).
