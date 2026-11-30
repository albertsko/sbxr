# sbxr guest kernels

The [guest-kernel contract](../../docs/decisions/0009-stage6-contracts.md#guest-kernel-user-decision-2026-11-30) defines the inputs, required configs and release gates. Each target builds on native Linux. [`mise.toml`](../../mise.toml) records the reviewed native OCI manifest digests in `KERNEL_BUILDER_AMD64` and `KERNEL_BUILDER_ARM64`. The kernel manifest uses `sbxr-kernel-builder@sha256:...` as an identity, not a registry address.

## Build without publishing

For a first pin or a recipe change, launch the [guest kernel workflow](../../.github/workflows/guest-kernel.yml) on the candidate branch with `builder_only` enabled. Each native runner compares two no-cache builds, including the complete OCI tar bytes. It reports the manifest and archive SHA-256 values and uploads `builder-review-<arch>`. This read-only dispatch neither requires nor changes a pin. It does not compile a kernel, assemble a release, attest or publish. The dispatchable workflow must already exist on the default branch for GitHub to accept a dispatch against another ref.

Before the workflow exists on the default branch, a coordinator push to `guest-kernel-builder-review/<name>` runs the same read-only builder comparison. These branches cannot compile or publish a kernel. Use the resulting evidence for first-pin review, never as an automatic pin update.

For the same comparison locally, use the pinned BuildKit, Dockerfile and inputs from CI. For example, on native Linux amd64, run:

```bash
mise run guest-kernel:build amd64 evidence builder-only
(cd evidence && sha256sum --check SHA256SUMS)
cat evidence/manifest.digest
```

Review the recipe diff, pinned inputs, package inventory and matching manifest digests. Submit the reviewed per-target values in a separate pin review before tagging. CI prints candidate digests, but never writes pins or uses an unpinned candidate to build kernels. A cache miss does not skip either run. The [shared apt relay](../apt-mirror/main.go) uses the cached repository indexes when available. Apt still authenticates them. `SBXR_APT_BLOCK_SNAPSHOT_POOL=1` exercises the package fallback.

With an admitted pin, run from the root of a clean checkout, once per native Linux host. Use Docker with OCI import enabled, the pinned BuildKit, `mise`, Go, `jq`, Git and the [staging tools](stage.sh):

```bash
arch=$(dpkg --print-architecture)
mkdir -p builds
mise run guest-kernel:build "$arch" "builds/$arch"
```

Collect both `builds/<arch>/` directories in the same clean checkout, then run:

```bash
mise exec -- scripts/guest-kernel/stage.sh "$PWD/verified-inputs"
mise exec -- scripts/guest-kernel/source.sh "$PWD/verified-inputs" builds assets
```

Use new output directories. [`release.sh`](release.sh) compares both builder manifests and complete OCI tar files. Normal builds reject a missing or different target pin before loading the first OCI archive with [`build-builder.sh load`](build-builder.sh). They run two isolated, network-disabled kernel builds and reject different binary archives or resolved configs. The `review/` directory next to each binary archive contains the resolved config and normalization report. [`source.sh`](source.sh) packages the producer tree at `HEAD`.

## Corresponding source

`sbxr-kernel-v<version>-<revision>-source.tar.gz` accompanies both binary archives at [the matching sbxr release](https://github.com/albertsko/sbxr/releases). Linux is distributed under GPL-2.0-only with the Linux syscall note where applicable. See `COPYING`, `LICENSES/` and individual source files for terms.

Inside the source companion:

- `upstream/linux.tar.xz` is the exact complete upstream source. `upstream/linux.tar.sign` signs the uncompressed tar. Revision `sbxr.1` applies no Linux patches.
- `seeds/` contains the exact libkrunfw input configs. `configs/` contains the resolved config for each shipped binary.
- `sbxr/` contains the tagged producer tree. Use `sbxr/mise.toml` for locks, `sbxr/scripts/guest-kernel/` for verification, fragments and compilation, and `sbxr/images/` and `sbxr/tasks/image/` for image installation. `sbxr-commit` identifies the producer commit.

To reproduce from a companion without downloading Linux or the seeds again, start in the extracted source directory. Use the checksums, detached-signature procedure, keyring and allowed fingerprint from the enclosed `sbxr/scripts/guest-kernel/stage.sh` to verify the enclosed inputs before extracting. Place the upstream source root at `inputs/src` (strip the top-level tar directory), copy `seeds/*.seed` and `upstream/linux.tar.*` into `inputs/`, and create an empty output directory. Run the Docker invocation in `sbxr/scripts/guest-kernel/release.sh` under `mise exec` from `sbxr/`, with `repo` set to the absolute `sbxr/` path, `inputs` set to the prepared directory, and `/out` mounted at the empty directory. Compare `review/kernel.config` with the enclosed config for the target.

## Release and pin admission

Require pin and workflow review and protect the `guest-kernel-v*` tag namespace with a GitHub tag ruleset. Only the [guest kernel workflow](../../.github/workflows/guest-kernel.yml) on a push of the protected annotated tag matching the build inputs may attest and create a release. The tagged commit must be reachable from `main` or `stage1/sbxr`. Pull requests, branch builds and manual dispatch cannot publish. Do not replace, delete or re-upload an existing revision. A failed post-publication check blocks pin admission.

Before committing release hashes, download both kernel archives, the matching source, both `.oci.tar` builders and `SHA256SUMS` into an empty directory. Set `tag` to the reviewed annotated tag and `commit` to its independently reviewed commit. Run:

```bash
repo=albertsko/sbxr
gh release download "$tag" --repo "$repo"
sha256sum --check --strict SHA256SUMS
for archive in *.tar.gz *.oci.tar SHA256SUMS; do
  gh attestation verify "$archive" --repo "$repo" \
    --signer-workflow "$repo/.github/workflows/guest-kernel.yml" \
    --source-ref "refs/tags/$tag" --source-digest "$commit"
done
sha256sum *.tar.gz *.oci.tar
```

Compare the kernel and source hashes with the reviewed build results and record the admitted consumer hashes in `mise.toml`. For a builder, check the release archive checksum for transport integrity and compare the enclosed OCI manifest digest to the reviewed target pin. These two hashes identify different objects. On the matching native Docker host, run `scripts/guest-kernel/build-builder.sh load "$arch" "$archive" "$reviewed_manifest_digest"` to import and verify the builder without a registry. `SHA256SUMS` alone does not establish trust. Publishing a producer release does not switch the guest image or satisfy the platform acceptance gates. For downstream binaries, preserve the matching source archive, tag, hash, durable source URL and GPL notice for as long as those binaries are available, including Homebrew bottles. Do not use an Actions artifact as the source offer.
