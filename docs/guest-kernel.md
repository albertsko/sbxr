# Guest kernel

The default image provides Ubuntu userspace and Docker. sbxr boots it with libkrun's external kernel
loader, the initramfs, and an ext4 disk. The custom kernel replaces the image's kernel and loadable
modules, not the physical host's kernel.

## Source and configuration

[`mise.toml`](../mise.toml) pins the Linux 6.18.y version and compressed source SHA-256.
Do not import fork patches or ship libkrunfw.
The [interface inventory](../scripts/guest-kernel/INTERFACES.md) records required kernel interfaces.

The [native builder](../scripts/guest-kernel/build.sh) resolves the captured target config with `olddefconfig`,
checks the resolved config, and builds once with distro LLVM from `/usr/bin`.
It validates the final stripped amd64 ELF or raw arm64 `Image`, then publishes a new candidate directory.
The [build instructions](../scripts/guest-kernel/README.md) list dependencies and output files.
Required Docker, filesystem, virtio, confinement, and firewall support must be builtin.
The guest checker tests running features without module indexes or `/boot` metadata.

[`deps.yml`](../.github/workflows/deps.yml) builds native Linux candidates for amd64 and arm64,
checks their configuration, and uploads the kernel and source payloads for release assembly.
[`e2e.yml`](../.github/workflows/e2e.yml) runs the explicit hardware shards, including `vm`.
A build or a skipped hardware test is not boot evidence.

## Update a 6.18.y security release

Use one PR for authentication, source pins, config review, and exact-candidate boot results:

1. Check the [kernel.org feed](https://www.kernel.org/releases.json) weekly, review updates at least monthly,
   and expedite relevant security fixes. For a normal bump, change only the version and compressed SHA-256
   assignments in `mise.toml`. Authenticate that source once before accepting its hash:

   ```bash
   work=$(mktemp -d)
   mise exec -- scripts/guest-kernel/stage.sh "$work/verified" --verify-signature
   ```

   Record the signer fingerprint and successful result in the PR.
   Follow the [trust policy](../scripts/guest-kernel/TRUST.md). A mirror checksum alone is not authentication.

2. Build both architectures on native Linux into fresh directories with `mise run guest-kernel:build`.
   Review both resolved config diffs, including new, renamed, and removed symbols.
   The build runs the shared config validator. Do not relax hardening to satisfy Moby's advisory options.
3. Boot the exact candidates through the VM shard. Use GitHub CI for Linux and macOS arm64 for local checks.
   Record the architecture and candidate checksum with each result. Linux arm64 build/load checks do not
   establish supported runtime coverage.
4. Run `mise run ci`. If a required capability, confinement, format, or boot check fails, do not accept the bump.
   Do not change VM capacity or trim userspace to hide a regression.

## Local producer reuse

The development [libkrun build task](../tasks/deps/libkrun/build) reuses installed output only when its input key
and artifact hashes match. The key covers the physical checkout path, host target, configured Go/Rust/mise
versions, compiler names and flags, module files, and the library producer, patches, tasks, and VMM sources.
Locks serialize producers that share checkout-local output.

This key does not fingerprint installed compiler or SDK bytes. After an in-place compiler, SDK, or OS upgrade,
remove the affected version/target entry under `${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/deps/libkrun` before building.
Kernel candidate builds use a new output directory. Neither workflow promises byte-identical rebuilds.

Signature-bump verification additionally depends on `stable.gpg`, the reviewed signer policy in `stage.sh`,
the detached signature, `gpgv`, and decompression tools. These authenticate admission of a new source hash,
not a repeated signature fetch in every normal build.

## Corresponding source

[`release.yml`](../.github/workflows/release.yml) publishes corresponding source assets beside the host
archives on [GitHub Releases](https://github.com/albertsko/sbxr/releases). For the selected release, download
`linux-<version>.tar.xz`, `kernel-amd64.config`, `kernel-arm64.config`, and `checksums.txt`. The release
also supplies guest-tool source tarballs and applied patch files. The tagged repository contains the
build and installation scripts. The [release assembler](../scripts/ci/release-assemble.sh) defines the asset set.
Verify the downloaded files against the matching release checksums and retain the release tag and source URLs.

Binary distributors must provide equivalent access to the exact corresponding source under
[GPLv2 section 3](https://www.gnu.org/licenses/old-licenses/gpl-2.0.html#section3).
See [LICENSES.md](../LICENSES.md) for the source offer and bundled notices.
Keep historical binary and corresponding source assets available while matching binaries remain available,
including Homebrew bottles. An expiring CI artifact or a link to the current upstream tree is not a source offer.
