# Guest kernel

The guest uses Ubuntu 26.04 userspace, Docker, libkrun's external kernel loader, the initramfs and ext4 disks.
The custom kernel replaces the Ubuntu kernel and loadable modules, not the host's kernel.

## Source and configuration

[`mise.toml`](../mise.toml) pins the native producer's Linux 6.18.y version and
compressed SHA-256. Native candidates replace the retired producer archive pins.
Do not import fork patches or ship libkrunfw.
The [interface inventory](../scripts/guest-kernel/INTERFACES.md) records required kernel interfaces.

The [native builder](../scripts/guest-kernel/build.sh) resolves the captured target config with `olddefconfig`,
checks the resolved config and builds once with distro LLVM from `/usr/bin`.
It validates the final stripped amd64 ELF or raw arm64 `Image`, then publishes a new candidate directory.
It never writes a package or reuses a builder image.
The [build instructions](../scripts/guest-kernel/README.md) list dependencies and output files.
Required Docker, filesystem, virtio, confinement and firewall support must be builtin.
The guest checker tests running features without module indexes or `/boot` metadata.

## Update a 6.18.y security release

Use one PR for authentication, source pins, config review and both exact-candidate boot results:

1. Check the [kernel.org feed](https://www.kernel.org/releases.json) weekly, review updates at least monthly
   and expedite relevant security fixes. For a normal bump, change only the version and compressed SHA-256
   assignments in `mise.toml`. Authenticate that source once before accepting its hash:

   ```bash
   work=$(mktemp -d)
   mise exec -- scripts/guest-kernel/stage.sh "$work/verified" --verify-signature
   ```

   Record the signer fingerprint and successful result in the PR.
   Follow the [trust policy](../scripts/guest-kernel/TRUST.md). A mirror checksum alone is not authentication.

2. Build both architectures on native Linux into fresh directories with `mise run guest-kernel:build`.
   Review both resolved config diffs, including new, renamed and removed symbols.
   The build runs the shared config validator .
   Do not relax hardening to satisfy Moby's advisory options.
3. Replacement VM hardware shards are pending. Do not treat the retired VM runner or a hardware skip as boot evidence.
4. Run `mise run ci`. If a required capability, confinement, format or boot check fails, do not accept the bump.
   Do not change VM capacity or trim userspace to hide a regression.
   This candidate workflow does not publish binaries, tags or source offers.

## Local producer reuse

The development [libkrun build task](../tasks/deps/libkrun/build) reuses installed output only when its input key
and artifact hashes match. The key covers the physical checkout path, host target, configured Go/Rust/mise
versions, compiler names and flags, module files, and the library producer, patches, tasks, and VMM sources.
Locks serialize producers that share checkout-local output.

This key does not fingerprint installed compiler or SDK bytes. After an in-place compiler, SDK, or OS upgrade,
remove the affected version/target entry under `${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/deps/libkrun` before building.
Kernel candidate builds use a new output directory. Neither workflow promises byte-identical rebuilds.

Signature-bump verification additionally depends on `stable.gpg`, the reviewed signer policy in `stage.sh`,
the detached signature, `gpgv` and decompression tools. These authenticate admission of a new source hash,
not a repeated signature fetch in every normal build.

## Corresponding source

The binary distributor must provide equivalent access to the exact corresponding source under
[GPLv2 section 3](https://www.gnu.org/licenses/old-licenses/gpl-2.0.html#section3).
Current releases publish sources first as a digest-bound OCI manifest.
See source retrieval (retired). Kernel and libkrun bumps use one PR
with source/config/patch changes and native checks. There are no separate producer tags to publish.
For revision `sbxr.2` the prescribed source asset is `sbxr-kernel-v6.18.65-sbxr.2-source.tar.gz` beside the
binary assets under `guest-kernel-v6.18.65-sbxr.2`. It contains the complete Linux source, licenses and notices,
all applied patches, seeds, fragments, resolved configs, pin metadata, and build and installation scripts/instructions.
Use the [historical retrieval and attestation instructions](../scripts/guest-kernel/README.md#corresponding-source).
Record the durable source URL, revision and digest in downstream binary notices, including Homebrew.
Retain the source while matching binaries are available, including the superseded `sbxr.1` release.
An expiring CI artifact or a link to the current upstream tree does not satisfy this release policy.
