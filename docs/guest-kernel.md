# Guest kernel

The guest uses Ubuntu 26.04 userspace, Docker, libkrun's external kernel loader, the initramfs and ext4 disks.
The custom kernel replaces the Ubuntu kernel and loadable modules, not the host's kernel.

## Source and configuration

The kernel version, source hashes and starting config pins are in `mise.toml`.
Do not import fork patches or ship libkrunfw.
The [interface inventory](../scripts/guest-kernel/INTERFACES.md) records required kernel interfaces.
`mise.toml` retains `KERNEL_BUILDER_ARM64` and `KERNEL_BUILDER_AMD64` as historical OCI builder identities.
The OCI producer is retired. The workflow only runs kernel checks until the native replacement lands.
No new kernel can be published in this interval. Published inputs and consumer pins remain unchanged.

Apply shared requirements and then architecture-specific fragments. Resolve with `olddefconfig` and inspect the resulting config, not just the fragments. Preserve other seed choices unless the change has a reviewed reason. Required Docker, filesystem, virtio, confinement and firewall support must be builtin. Check `modules.builtin` and `modules.builtin.modinfo` against kmod lookups. Do not ship `.ko` files or enable TSI. Use the raw `Image` on arm64 and linked ELF `vmlinux` on amd64.

## Update a 6.18.y security release

The following admission policy applies when the replacement producer is available.
Do not run the retired producer from this checkout. See the [source retrieval instructions](../scripts/guest-kernel/README.md)
for historical releases.

1. Check the [kernel.org feed](https://www.kernel.org/releases.json) weekly, review updates at least monthly and expedite relevant security fixes. Pin the exact version, compressed SHA-256 and epoch. Follow the [kernel.org signature procedure](https://www.kernel.org/signature.html): verify the detached signature on the **decompressed tar** with the independently authenticated maintainer key, before extraction. A checksum from the source mirror alone is insufficient.
2. Review both resolved config diffs, including new, renamed and removed symbols. Verify both builds with [Moby's Docker 29.10.1 checker](https://github.com/moby/moby/blob/54cd494d0b39abfc7a958fcc876f706271f8b909/contrib/check-config.sh). On Linux, run `bash e2e/testdata/kernel/check.sh PATH/TO/kernel.config`. The same script runs in the VM. The checker reports advisory options for cgroup v1 networking, SELinux, legacy vsyscall emulation, SCTP, encrypted Swarm, macvlan/ipvlan, FTP/TFTP helpers and alternate storage backends. Do not relax hardening to make advisory checks pass.
3. Rebuild twice with pinned inputs and compare hashes for each architecture.
   Verify loader format/ranges, manifest hashes and source contents. Record the exact release/config hash tested.
   Run `mise run ci`, `mise run test:vm` and `mise run test:e2e` on macOS arm64 and hosted Linux amd64.
   Compile and statically check Linux arm64. Linux arm64 runtime remains deferred.
4. If a required capability, confinement or reproducibility check fails, do not promote.
   Do not change VM capacity or trim userspace to hide a regression.
5. With publication approval, use a **new annotated release tag** for the revision.
   Publish the two architecture binaries, matching source and checksum list.
   Verify attestation identity, ref and downloaded bytes before updating consumer pins.
   Never replace a published asset. Run exact-archive acceptance for the downstream product.

## Corresponding source

The binary distributor must provide equivalent access to the exact corresponding source under [GPLv2 section 3](https://www.gnu.org/licenses/old-licenses/gpl-2.0.html#section3). For revision `sbxr.2` the prescribed source asset is `sbxr-kernel-v6.18.65-sbxr.2-source.tar.gz` beside the binary assets under `guest-kernel-v6.18.65-sbxr.2`. It contains the complete Linux source, licenses and notices, all applied patches, seeds, fragments, resolved configs, pin metadata, and build and installation scripts/instructions. Record the durable source URL, revision and digest in downstream binary notices, including Homebrew. Retain the source while matching binaries are available, including the superseded `sbxr.1` release. An expiring CI artifact or a link to the current upstream tree does not satisfy this release policy.
