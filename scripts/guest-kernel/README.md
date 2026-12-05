# sbxr guest kernels

The [interface inventory](INTERFACES.md) defines the required kernel interfaces.
The previous OCI producer is retired. No kernel build or publication task is available until its native replacement lands.
The [guest kernel workflow](../../.github/workflows/guest-kernel.yml) runs only `mise run guest-kernel:check` on PRs and `main`.
Published kernel assets and consumer pins in [`mise.toml`](../../mise.toml) remain unchanged.
The retained fragments, build and staging sources support the replacement producer.

## Shipped configuration baseline

[`config/amd64.full.config`](config/amd64.full.config) and [`config/arm64.full.config`](config/arm64.full.config)
are byte-for-byte copies of `kernel.config` from release
[`guest-kernel-v6.18.65-sbxr.2`](https://github.com/albertsko/sbxr/releases/tag/guest-kernel-v6.18.65-sbxr.2):

- `sbxr-kernel-v6.18.65-sbxr.2-linux-amd64.tar.gz`
- `sbxr-kernel-v6.18.65-sbxr.2-linux-arm64.tar.gz`

Each archive was authenticated against its `KERNEL_ARCHIVE_SHA256_AMD64` or `KERNEL_ARCHIVE_SHA256_ARM64`
consumer pin in [`mise.toml`](../../mise.toml), then extracted with `tar -xOzf ARCHIVE kernel.config`.
Both imports were checked with `cmp` against a fresh extraction. They are not regenerated from seeds or a host's `/boot`.
The commit introducing these files preserves the shipped baseline even after later configuration trimming removes them.
For Kconfig equivalence, resolve each baseline with upstream Linux 6.18.65 and its recorded
`Ubuntu clang version 21.1.8 (6ubuntu1)` compiler and LLD 21.1.8 on native Linux for that architecture.
Run `olddefconfig` in a fresh object directory and require `scripts/diffconfig` to report no symbol/value changes.
Do not filter compiler capability symbols or treat import identity alone as Kconfig equivalence.

## Corresponding source

`sbxr-kernel-v<version>-<revision>-source.tar.gz` accompanies both binary archives at [the matching sbxr release](https://github.com/albertsko/sbxr/releases).
Linux is distributed under GPL-2.0-only with the Linux syscall note where applicable.
See `COPYING`, `LICENSES/` and individual source files for terms.

Inside the historical source companion:

- `upstream/linux.tar.xz` is the exact complete upstream source. `upstream/linux.tar.sign` signs the uncompressed tar.
- `seeds/` contains the exact libkrunfw input configs. `configs/` contains the resolved config for each shipped binary.
- `sbxr/` contains the tagged producer tree, including its original verification and build instructions. `sbxr-commit` identifies that commit.

Retrieve historical source and verification evidence with the reviewed annotated `tag` and independently reviewed `commit`:

```bash
repo=albertsko/sbxr
gh release download "$tag" --repo "$repo"
sha256sum --check --strict SHA256SUMS
for archive in *.tar.gz *.oci.tar SHA256SUMS; do
  gh attestation verify "$archive" --repo "$repo" \
    --signer-workflow "$repo/.github/workflows/guest-kernel.yml" \
    --source-ref "refs/tags/$tag" --source-digest "$commit"
done
```

`SHA256SUMS` alone does not establish trust. The historical `KERNEL_BUILDER_AMD64` and `KERNEL_BUILDER_ARM64`
pins identify OCI manifests, not registry addresses or complete archive hashes.
Use the matching source companion for historical producer details, not the current check-only workflow.
Never replace, delete or re-upload a published revision.
Preserve the matching source archive, tag, hash, durable source URL and GPL notice while downstream binaries remain available,
including Homebrew bottles. An expiring Actions artifact is not a source offer.
