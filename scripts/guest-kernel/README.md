# sbxr guest kernels

The [interface inventory](INTERFACES.md) defines the required kernel interfaces.
Build a candidate on native Linux with distro LLVM:

```bash
mise run guest-kernel:build arm64 /absolute/new-candidate
```

Use `amd64` on native x86_64 Linux. Darwin and cross builds are rejected.
Install `build-essential clang lld llvm bc bison flex libelf-dev libssl-dev pkg-config xz-utils gpgv curl`
from the live distro archives. LLVM comes from `/usr/bin`, not a runner tool cache.
The output directory must be new. It becomes visible only after validation succeeds and contains:

- `kernel`: raw arm64 `Image` or stripped amd64 ELF, checked by `kernel-format`.
- `kernel.config`: the resolved config, checked by `kernel-config` and the guest feature checker.
- `kernel.release`: one literal line from `make kernelrelease`.
- `linux.tar.xz`: the authenticated complete upstream source for later release-source assembly.

The [workflow](../../.github/workflows/native.yml) builds both architectures on native Ubuntu runners
for every PR, `main` push and manual dispatch. The amd64 job checks stripping, checks defconfig completeness
with Ubuntu 26.04 LLVM 21, and boots its exact candidate with KVM.
The hosted arm64 job checks build and format only. A physical Apple Silicon Mac boots the arm64 candidate
built inside Lima `sbxr-linux` on a shared path:

```bash
SBXR_VM_KERNEL_DIR=/absolute/new-candidate SBXR_VM_TEST_RUN='^TestKernelAcceptance$' \
  SBXR_VM_PACKAGES=./internal/host/guestproxytest mise run test:vm
```

This creates a private test fixture, logs the copied kernel's SHA-256, requires a non-skipped acceptance pass
and rechecks the bytes after boot. It never rewrites the cached image or its attribution.
There is no separate kernel publication task. The release train consumes the same-run native candidate.
Historical published assets remain available, but their consumer pins are retired.
Producer pins live only in [`source-pin.sh`](source-pin.sh).
See the [one-PR bump procedure](../../docs/guest-kernel.md#update-a-618y-security-release).

## Maintained configuration

[`config/amd64.defconfig`](config/amd64.defconfig) and [`config/arm64.defconfig`](config/arm64.defconfig)
are the only build seeds. The builder copies the target defconfig to `.config`, runs `olddefconfig`,
then checks the resolved result against the shared interface assertions and the guest feature checker.
The assertion files are postconditions, not extra seed inputs. No distro or third-party config is used by the build.

The defconfigs start from `savedefconfig` of the captured baseline resolved with distro LLVM 21.
Choices are grouped by consumer. Keep explicit ext4, ACL, security-xattr and script support and the
module exclusion even when Kconfig defaults omit them from `savedefconfig`.
Keep FUSE for BuildKit, but explicitly disable unused virtio-fs in candidates.
The historical archive assertions do not require virtio-fs to be disabled.

The guest has no Android Binder, CAN, graphical/input-device or nested-hypervisor consumer.
Those drivers and their selected helpers are removed. Persistent-memory/DAX and virtio-mem are not the
virtio-blk root/data or balloon-reporting interfaces. Legacy partition parsers and VFAT are not used by
the raw ext4 images. Arm64 also drops dynamic device-tree overlays, compressed device firmware and the
inherited Fedora build salt. Serial consoles, virtio transports, CPU mitigations, executable formats,
initramfs decoders, Docker networking, LSM selection and loader layout remain checked.

At each kernel bump, resolve the old full baseline and the new defconfig with the same tools.
Review `scripts/diffconfig` by consumer, not line count. Run `savedefconfig` and preserve every nondefault
choice in the maintained seed. The native amd64 CI check rejects missing assignments from that output.
Build and boot both final candidates. For the full VM suite, omit the focused test/package selectors
from the command above.

## Historical shipped configuration baseline

Commit [`6ad3a3c`](https://github.com/albertsko/sbxr/commit/6ad3a3c) preserves
`config/amd64.full.config` and `config/arm64.full.config`,
byte-for-byte copies of `kernel.config` from release
[`guest-kernel-v6.18.65-sbxr.2`](https://github.com/albertsko/sbxr/releases/tag/guest-kernel-v6.18.65-sbxr.2):

- `sbxr-kernel-v6.18.65-sbxr.2-linux-amd64.tar.gz`
- `sbxr-kernel-v6.18.65-sbxr.2-linux-arm64.tar.gz`

Each archive was authenticated against its `KERNEL_ARCHIVE_SHA256_AMD64` or `KERNEL_ARCHIVE_SHA256_ARM64`
consumer pin in [`mise.toml`](../../mise.toml), then extracted with `tar -xOzf ARCHIVE kernel.config`.
Both imports were checked with `cmp` against a fresh extraction. They were not regenerated from seeds or a host's `/boot`.
The full files now live in that commit, not in the build inputs.
For Kconfig equivalence, resolve each baseline with upstream Linux 6.18.65 and its recorded
`Ubuntu clang version 21.1.8 (6ubuntu1)` compiler and LLD 21.1.8 on native Linux for that architecture.
Run `olddefconfig` in a fresh object directory and require `scripts/diffconfig` to report no symbol/value changes.
Do not filter compiler capability symbols or treat import identity alone as Kconfig equivalence.

## Corresponding source

Current releases put kernel sources, resolved configs and build inputs in the
[digest-bound source image](../../docs/guest-delivery.md#sources-and-package-alerts), published before the guest.
The following instructions apply to historical producer releases. Keep these assets available.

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
Use the matching source companion for historical producer details, not the current candidate workflow.
Never replace, delete or re-upload a published revision.
Preserve the matching source archive, tag, hash, durable source URL and GPL notice while downstream binaries remain available,
including Homebrew bottles. An expiring Actions artifact is not a source offer.
