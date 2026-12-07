# Packaging

The v0.2.0 release pipeline builds host archives with the kernel, initramfs, libkrun, and macOS Keychain
helper. Each archive includes [LICENSES.md](../LICENSES.md) and third-party notices.

## Release pipeline

- [`deps.yml`](../.github/workflows/deps.yml) builds libkrun, guest kernels, and guest tools for the target architectures.
- [`release.yml`](../.github/workflows/release.yml) accepts annotated semantic version tags, runs CI,
  assembles archives and corresponding source assets, and verifies the candidate on Linux and macOS.
  Each version component must be `0` or a number of at most nine digits without leading zeros.
- On a macOS arm64 host with HVF, run `scripts/ci/verify-release-local.sh RUN_ID` against the release
  workflow run. The [verifier](../scripts/ci/verify-release-local.sh) checks candidate identity and
  prerequisites, then boots the archived payload for the local smoke check.
- Publication uses the protected `release-promotion` environment. The Homebrew tap update uses
  `TAP_DEPLOY_KEY` and rejects a downgrade. The publisher prepares and validates the tap commit while
  the release is a draft, makes the release public, then pushes the prepared checkout without forcing.
  A failed release publication leaves the public tap unchanged. A failed tap push can be retried.

Host releases record the current `ghcr.io/albertsko/sbxr-docker:latest` digest in the release notes.
The separate [`image.yml`](../.github/workflows/image.yml) workflow publishes the default image.
Keep historical binary and corresponding source assets available. See [Guest kernel](../docs/guest-kernel.md)
and [LICENSES.md](../LICENSES.md) for source distribution requirements.

## macOS signing and Keychain

[Host entitlements](entitlements.plist) allow the host binary to use HVF.
The [build task](../tasks/build) signs local macOS host binaries with these entitlements.
Release verification checks the signing receipt against the binary extracted from the archive.

The Keychain helper is a separately versioned artifact under [keychain-helper](keychain-helper/v2/README.md).
Its version, protocol and final signed digest are pinned in [mise.toml](../mise.toml).
The [helper task](../tasks/keychain-helper) verifies and copies those bytes.
Routine installations must not rebuild or re-sign the helper.
The [Keychain CI check](../scripts/ci/keychain.sh) verifies reproducibility and installed identity behavior.
