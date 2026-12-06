# Packaging

The v0.1 guest and compatibility producers are retired. Release wiring returns with the v0.2 default image.
Keep historical binary and source assets available. Preserve the protected `release-promotion` environment.

## macOS signing and Keychain

[Host entitlements](entitlements.plist) allow the host binary to use HVF.
The [build task](../tasks/build) signs local macOS host binaries with these entitlements.

The Keychain helper is a separately versioned artifact under [keychain-helper](keychain-helper/v2/README.md).
Its version, protocol and final signed digest are pinned in [mise.toml](../mise.toml).
The [helper task](../tasks/keychain-helper) verifies and copies those bytes.
Routine installations must not rebuild or re-sign the helper.
The [Keychain CI check](../scripts/ci/keychain.sh) verifies reproducibility and installed identity behavior.
