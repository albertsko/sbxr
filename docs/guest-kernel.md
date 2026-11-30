# Guest kernel

The [Stage 6 decision](decisions/0009-stage6-contracts.md#guest-kernel-user-decision-2026-11-30) retains Ubuntu 26.04 userspace, Docker, libkrun's external kernel loader, the initramfs and ext4 disks. It replaces the Ubuntu kernel and loadable modules, not the host's kernel. Approval of the design is not approval to promote an untested binary.

## Source and configuration

The first target is [Linux 6.18.65](https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.18.65.tar.xz). The two starting configs come from [libkrunfw commit `2169591`](https://github.com/smol-machines/libkrunfw/tree/216959180aca9b7c56125d48a121ae91f0b77d03). Do not import fork patches or ship libkrunfw. The approved hashes, signer policy, config requirements, exclusions and artifact layout are in [K2-K7](decisions/0009-stage6-contracts.md#k2-source-and-seed-verification). `mise.toml` is the build pin authority, including `KERNEL_BUILDER_ARM64` and `KERNEL_BUILDER_AMD64` for the native OCI builders.

Apply shared requirements and then architecture-specific fragments. Resolve with `olddefconfig` and inspect the resulting config, not just the fragments. Preserve other seed choices unless the change has a reviewed reason. Required Docker, filesystem, virtio, confinement and firewall support must be builtin. Check `modules.builtin` and `modules.builtin.modinfo` against kmod lookups. Do not ship `.ko` files or enable TSI. Use the raw `Image` on arm64 and linked ELF `vmlinux` on amd64.

## Update a 6.18.y security release

1. Check the [kernel.org feed](https://www.kernel.org/releases.json) weekly, review updates at least monthly and expedite relevant security fixes. Pin the exact version, compressed SHA-256 and epoch. Follow the [kernel.org signature procedure](https://www.kernel.org/signature.html): verify the detached signature on the **decompressed tar** with the independently authenticated maintainer key, before extraction. A checksum from the source mirror alone is insufficient.
2. Review both resolved config diffs, including new, renamed and removed symbols. Verify both builds with [Moby's Docker 29.10.1 checker](https://github.com/moby/moby/blob/54cd494d0b39abfc7a958fcc876f706271f8b909/contrib/check-config.sh). On Linux, run `bash e2e/testdata/kernel/check.sh PATH/TO/kernel.config`. The same script runs in the VM. The checker reports advisory options for cgroup v1 networking, SELinux, legacy vsyscall emulation, SCTP, encrypted Swarm, macvlan/ipvlan, FTP/TFTP helpers and alternate storage backends. Do not relax hardening to make advisory checks pass.
3. Rebuild twice with pinned inputs and compare hashes for each architecture. Verify loader format/ranges, manifest hashes and source contents. Record the exact release/config hash tested. Run `mise run ci`, `mise run test:vm` and `mise run test:e2e` on macOS arm64 and hosted Linux amd64. Compile and statically check Linux arm64. Linux arm64 runtime remains deferred for Stage 6.
4. Compare the old and new kernels as described below. If a required capability, confinement, reproducibility or physical-memory gate fails, do not promote. Do not change VM capacity or trim userspace to hide a regression.
5. With publication approval, use a **new annotated release tag** for the revision. Publish the two architecture binaries, matching source and checksum list according to [K7](decisions/0009-stage6-contracts.md#k7-release-pins-and-corresponding-source). Verify attestation identity, ref and downloaded bytes before updating consumer pins. Never replace a published asset. Run exact-archive acceptance for the downstream product.

## Measure before promotion

Keep the baseline and candidate worktrees and their artifacts separate. Use the same physical host, OS, helper/libkrun, VM size, userspace, harness and data-state procedure. Stop other workloads. On the shared Mac, obtain coordinator approval and use the exclusive measurement wrapper for each invocation. Never substitute a diagnostic dylib for acceptance.

```sh
# Run in each worktree, using its actual input .deb or kernel release archive.
SBXR_MEASURE_HOST_CONDITION=quiet \
  SBXR_MEASURE_KERNEL_ARCHIVE=/path/to/kernel-input-archive \
  mise run test:measure
# Separate boot for attribution. Do not mix its samples into the acceptance run.
mise run measure:diagnose reclaim
# Compare the two run directories printed by test:measure.
uv run --no-project tasks/measure/kernel.py compare /path/to/ubuntu-run /path/to/candidate-run
```

The comparison reports kernel, initramfs, root and archive bytes, amd64 `PT_LOAD` file/memory totals, and start-to-successful-`docker info` for newly created and persisted hosts. Keep `stage5-measurements.json`, host hardware, hashes, raw physical counters, diagnostics and failure receipts. Require at least three quiet off/on pairs, median system-wide growth strictly below 768 MiB for `v0.1.0` ([0012](decisions/0012-v0.1.0-release-waivers.md) W1), and report the range and 384 MiB target. Boot time is an observation rather than a pass threshold. A missing archive or unmatched control prevents a promotion comparison.

## Corresponding source

The binary distributor must provide equivalent access to the exact corresponding source under [GPLv2 section 3](https://www.gnu.org/licenses/old-licenses/gpl-2.0.html#section3). For revision `sbxr.2` the prescribed source asset is `sbxr-kernel-v6.18.65-sbxr.2-source.tar.gz` beside the binary assets under `guest-kernel-v6.18.65-sbxr.2`. It contains the complete Linux source, licenses and notices, all applied patches, seeds, fragments, resolved configs, pin metadata, and build and installation scripts/instructions. Record the durable source URL, revision and digest in downstream binary notices, including Homebrew. Retain the source while matching binaries are available, including the superseded `sbxr.1` release. An expiring CI artifact or a link to the current upstream tree does not satisfy this release policy.
