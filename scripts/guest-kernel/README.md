# sbxr guest kernels

The [guest-kernel contract](../../docs/decisions/0009-stage6-contracts.md#guest-kernel-user-decision-2026-11-30) defines the inputs, required configs and release gates. The builder runs on Linux amd64 for both targets. The producer reads the complete builder OCI reference from `builder.ref`, independently of the image consumer's post-release `KERNEL_BUILDER` pin. A tag or base digest is not a substitute. Before the first branch or tag build, the coordinator must make the exact local builder manifest and layers anonymously readable at the registry reference in `builder.ref`. Copy the existing OCI image without rebuilding or changing its media types and verify the registry manifest digest. Do not tag a kernel release until the branch build succeeds.

## Build without publishing

Prepare a local builder with `mise exec -- scripts/guest-kernel/build-builder.sh amd64 sbxr-kernel-builder:review builder-metadata.json`. On an arm64 host, replace `amd64` with `arm64` and choose a distinct preview tag. Each build uses the [shared apt relay](../apt-mirror/main.go) on its own loopback port. `SBXR_APT_BLOCK_SNAPSHOT_POOL=1` uses the relay's fallback for package bytes while apt still selects packages from signed snapshot indexes. Inspect the built image and package inventory before admitting its registry digest. A local tag is not a release pin.

From the root of a clean checkout on Linux amd64 with Docker, `mise`, Git, GNU tar, gzip, xz, GnuPG and the staging tools installed:

```bash
mkdir builds
mise exec -- scripts/guest-kernel/release.sh amd64 builds/amd64
mise exec -- scripts/guest-kernel/release.sh arm64 builds/arm64
mise exec -- scripts/guest-kernel/stage.sh "$PWD/verified-inputs"
mise exec -- scripts/guest-kernel/source.sh "$PWD/verified-inputs" builds assets
```

Use new output directories. `release.sh` stages the verified source and seeds, then starts two fresh containers per target without a network. It rejects different archives or resolved configs. The `review/` directory next to each binary archive contains review evidence. Compare the resolved configs and normalization reports before admitting a revision. `source.sh` packages the producer tree at `HEAD`, so do not use a dirty tree to create release artifacts.

For fast local previews on arm64, use the arm64 build of the pinned toolchain, not an emulated amd64 container. Keep its actual builder identity in the manifest. Compare the kernel, resolved config, map and builtin metadata against a canonical build before claiming cross-host reproducibility. Binary archives can differ even when these members match because the manifest records the builder identity. Never promote a preview digest as a canonical release pin.

## Corresponding source

`sbxr-kernel-v<version>-<revision>-source.tar.gz` accompanies both binary archives at [the matching sbxr release](https://github.com/albertsko/sbxr/releases). Linux is distributed under GPL-2.0-only with the Linux syscall note where applicable. See `COPYING`, `LICENSES/` and individual source files for terms.

Inside the source companion:

- `upstream/linux.tar.xz` is the exact complete upstream source. `upstream/linux.tar.sign` signs the uncompressed tar. Revision `sbxr.1` applies no Linux patches.
- `seeds/` contains the exact libkrunfw input configs. `configs/` contains the resolved config for each shipped binary.
- `sbxr/` contains the tagged producer tree. Use `sbxr/mise.toml` for locks, `sbxr/scripts/guest-kernel/` for verification, fragments and compilation, and `sbxr/images/` and `sbxr/tasks/image/` for image installation. `sbxr-commit` identifies the producer commit.

To reproduce from a companion without downloading Linux or the seeds again, start in the extracted source directory. Use the checksums, detached-signature procedure, keyring and allowed fingerprint from the enclosed `sbxr/scripts/guest-kernel/stage.sh` to verify the enclosed inputs before extracting. Place the upstream source root at `inputs/src` (strip the top-level tar directory), copy `seeds/*.seed` and `upstream/linux.tar.*` into `inputs/`, and create an empty output directory. Run the Docker invocation in `sbxr/scripts/guest-kernel/release.sh` under `mise exec` from `sbxr/`, with `repo` set to the absolute `sbxr/` path, `inputs` set to the prepared directory, and `/out` mounted at the empty directory. Compare `review/kernel.config` with the enclosed config for the target.

## Release and pin admission

Protect the `guest-kernel-v*` tag namespace with a GitHub tag ruleset. Only the [guest kernel workflow](../../.github/workflows/guest-kernel.yml) on a push of the protected annotated tag matching the build inputs may attest and create a release. Pull requests, branch builds and manual dispatch cannot publish. Do not replace, delete or re-upload an existing revision. A failed post-publication check blocks pin admission.

Before committing release hashes, download the three archives and `SHA256SUMS` from the release into an empty directory. Set `tag` to the reviewed annotated tag and `commit` to its independently reviewed commit. Run:

```bash
repo=albertsko/sbxr
gh release download "$tag" --repo "$repo"
sha256sum --check --strict SHA256SUMS
for archive in *.tar.gz; do
  gh attestation verify "$archive" --repo "$repo" \
    --signer-workflow "$repo/.github/workflows/guest-kernel.yml" \
    --source-ref "refs/tags/$tag" --source-digest "$commit"
done
sha256sum *.tar.gz
```

Compare all three hashes with the reviewed build results and record the downloaded hashes in `mise.toml`. `SHA256SUMS` alone does not establish trust. Publishing a producer release does not switch the guest image or satisfy the platform acceptance gates. For downstream binaries, preserve the matching source archive, tag, hash, durable source URL and GPL notice for as long as those binaries are available, including Homebrew bottles. Do not use an Actions artifact as the source offer.
