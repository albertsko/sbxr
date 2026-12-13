# Releases

## Rehearse without publishing

1. Use a clean, reviewed checkout on Apple silicon with nested virtualization. Follow [Development](development.md), install Lima with the `vz` driver, and give `gh` read access. Run `mise run components` with the matching kernel, configuration, library, and headers. Investigate checksum mismatches instead of bypassing them.
2. Select a successful [Linux KVM run](../.github/workflows/linux-kvm.yml) for the same commit. Use one run attempt for all artifacts. Run `mise run rehearse RUN_ID` with its numeric ID before the artifacts expire.
3. Before `mise run clean`, copy `bin/rehearsal/run-RUN_ID/` outside the checkout. Save the public key, its fingerprint, the `SHA256SUMS` digest, commit, run ID, and attempt separately.

To verify a restored copy offline, use a trusted checkout and the configured Go toolchain. Compare the key fingerprint with your separate record, then verify the payload:

```sh
shasum -a 256 "$PUBLIC_KEY"
mise run rehearsal-verify "$PAYLOAD" "$PUBLIC_KEY" "$COMMIT" "$RUN_ID" "$ATTEMPT"
```

The rehearsal signature detects changes after staging. It does not authenticate runners or authorize publication. A synthetic upgrade baseline and an isolated registry do not prove a public upgrade or image pull.

## Requirements before publication

- **Components:** Verify upstream sources and release the kernel and `libkrun` independently. Bump the revision for recipe, patch, or configuration changes. Never replace published artifacts. The first release predeclares the verified checksums. For later releases, update the identity and checksums together in a separate PR.
- **Default image:** Build both architectures from `ubuntu:26.04` with current packages. Inventory packages and test by digest. Promote only the tested index to `latest`. Record that digest in the host release without rebuilding the image.
- **Host:** Bundle checksum-verified released components without rebuilding them. Sign macOS binaries with virtualization entitlements. Test the exact archives, Homebrew installs, and upgrades on macOS arm64 and Linux amd64 and arm64. Verify standalone Linux packages on glibc 2.35 without Homebrew libraries.
- **Evidence:** On each target, load the bundled library from the packaged CLI, create and release a virtualization context, and boot a hardware-backed VM. Record the OS, architecture, build, and results. Skips do not count. Require trusted verification and approval before publishing the tested bytes.
- **Distribution:** Isolate publishing credentials and writable caches from untrusted builds. Publish checksums, licenses, matching sources, configurations, patches, and recipes. Retain historical artifacts and fulfill source offers for at least three years.

## Publish from reviewed `main`

1. Enable immutable releases. Restrict the `release` environment to `main` and require maintainer review. Rehearse the successful `main` push as above. Image publication requires a successful first attempt. Never promote a PR run.
2. Run `mise run release-assets RUN_ID KIND` separately for `kernel`, `libkrun`, then `image`. The image step needs `uv`, `gpgv`, Python 3.11+ and network access. Review the sources, notices and receipts under `bin/rehearsal/supplements/RUN_ID/` before distribution.
3. For each approved release, create and push its annotated tag at the tested commit. Use the tag message to open the release notes. Upload every file in `bin/releases/TAG/` to a draft with `gh release create TAG --verify-tag --draft --notes-from-tag bin/releases/TAG/*`. Dispatch [Publish approved draft](../.github/workflows/publish.yml) with the draft ID and independently verified digest of `SHA256SUMS`. Only host releases qualify as latest.
4. Dispatch [Image release](../.github/workflows/image-release.yml) for `candidate`, verify the registry digest, then promote the same digest with `latest`. Confirm anonymous access before shipping the host.
5. Dispatch [Linux KVM](../.github/workflows/linux-kvm.yml) with `image_run` set to the original run ID. Run `mise run rehearse HOST_RUN_ID IMAGE_RUN_ID` and `mise run release-assets HOST_RUN_ID host`. Review and publish as in step 3.
6. Render the formula with `go run ./cmd/sbxr-tap release VERSION PAYLOAD/host CURRENT_FORMULA` (use `-` only for first install). Update the tap without overwriting newer changes. Test the public [Quickstart](../README.md) on all targets.
