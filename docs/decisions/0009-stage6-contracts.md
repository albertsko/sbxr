# 0009: Stage 6 contracts (Phase B and release milestone)

Stage 6 builds on decisions 0003-0008. Security precedence, credential isolation, explicit root upgrades, complete idle evidence, and the no-test-doubles rule remain unchanged. No performance or distribution result may weaken them.

## H1. Phase A baseline precedes stripping

Freeze the unstripped image and input pins. Record its compressed root size, boot-to-working-`docker info`, and paired physical memory growth before removing files/packages or adding unit masks.

Run `mise run test:measure` on a quiet physical host with the VM lock. Save failed JSON and logs. A failure blocks Phase B stripping under decision 0008 G15. Diagnose non-stripping causes and retain the original failed baseline alongside a later passing baseline. Inventory and release tooling may proceed without stripping.

Record commit, harness revision, image content key and manifest digest, package inventory, libkrun/kernel/helper digests, tool versions, physical hardware/OS, guest CPU/RAM, idle timing, and fresh-versus-reused data state. Image builds and unrelated workloads must not run during physical measurements.

Sources: `PROMPT.md:58-59,237-240,267`; decision 0008 G15; decision 0001 Stage 6.

## H2. Memory acceptance and timing

Use `test:measure`, not full-suite e2e memory on a busy host, for acceptance. Retain at least the existing three paired VM-off and running-idle VM-on samples. Confirm no worker exists for off samples and a complete, continuous five-second passive idle countdown for on samples. The VM must still be running at the on sample.

On macOS, used bytes are `(wired + max(anonymous - purgeable, 0) + compressor) * page_size`. On Linux, use `MemTotal - MemAvailable`, converted from KiB. Compute each on-minus-off delta, its median, and range. Save raw counters and samples, target/limit verdicts, timing, provenance, and any failure in JSON on every run.

For `v0.1.0` to `v0.1.3`, [0012](0012-v0.1.0-release-waivers.md) W1, [0013](0013-v0.1.1-release-waivers.md), [0014](0014-v0.1.2-helper-parents-and-waivers.md) and [0015](0015-v0.1.3-showcase-fixes-and-waivers.md) raise the hard limit to 768 MiB. Require median growth strictly below 576 MiB, following "under" in `PROMPT.md`. Report whether it meets the 384 MiB target. Correct the current equality-accepting hard-limit comparison. Do not change the metric, redefine idle, or substitute configured memory, RSS, or footprint.

Keep client-start-to-successful-`docker info` and admitted-demand-to-safe-ready wake durations. Add a VM-start marker for strict spawn-to-successful-info measurement. Label first boot with fresh data separately from repeated wake with persistent data. Report all samples and variation. There is no new numeric wake-time budget.

Repeat matched controls when effects are near observed variation. Keep negative and inconclusive results. Do not retry a failing test automatically or select only favorable runs. Separate diagnostic probes from acceptance. Guest shells, extra Docker queries, cache drops, and instrumentation can perturb the result.

Sources: `PROMPT.md:22,237-239,263,267`; `e2e/stage5_measure_test.go:65-181`; `tasks/test-measure`; decision 0008 G15.

## H3. Memory attribution and ranked experiments

The current 2 GiB setting is guest capacity, not physical growth. Root/data storage is virtio-blk/ext4. The current worker does not attach virtio-fs shares or a DAX window. Do not assign baseline growth to an absent DAX cache.

Run these steps in order, repeating H2 after each accepted change:

1. Establish a clean-store baseline. Separately repeat after a fixed pull/build workload on a reused data disk. Record reclaim over time without replacing the fixed acceptance checkpoint.
2. Verify `CONFIG_PAGE_REPORTING`, balloon driver binding, negotiated reporting, and libkrun replacement/fallback behavior. Use controlled touch/free in a separate diagnostic pass. Distinguish reported bytes, whole aligned blocks, successful replacements, fallback bytes, and actual physical delta. Source-level support or a successful setter is not proof of host memory return.
3. Attribute guest anonymous demand, clean/dirty cache, slab, page tables, and kernel stacks. Use `/proc/meminfo`, selected slab counters, service cgroup `memory.stat`, and per-process PSS/private dirty. Cover dockerd, containerd, embedded and container BuildKit, systemd, guest agent, and Docker proxy. Measure short-lived Buildx/systemd query peaks. Host daemon/worker RSS is explanatory only. Do not add overlapping cgroup, cache, guest, and host measurements together.
4. Sweep guest capacity through 1536 and 1024 MiB with per-host overrides. Try 768 and 512 MiB only if diagnostics and workloads justify them. Choose the largest tested default meeting H2 without workflow failures or unacceptable pressure. Keep larger explicit overrides. Until evidence exists, keep the current default.
5. If measured demand warrants it, reduce observer subprocess/allocation cost, bounded journal/log cost, or a confirmed unused engine activity. Preserve authoritative evidence, observation deadlines, and fail-closed unknown handling. Tune cache pressure or writeback only for an identified consumer, one change at a time.
6. After H1 passes, apply H4's measured stripping trials.

A broken reclaim path could retain hundreds of MiB, but only measured touched free pages bound that benefit. Lower capacity or observer changes may save little. Inactive package removal mainly saves disk bytes. No step has a promised memory reduction.

Linux default reporting discards reported free backing with `MADV_DONTNEED`. macOS default does not release guest-written pages. Darwin already requests replacement, which releases whole aligned 2 MiB blocks and can fall back at startup. Neither path evicts live guest pages. `krun_set_vm_config` changes boot capacity, not live memory. No usable live balloon-target or memory-hotplug controller is established for the pinned sbxr API.

On entry to a new, proven zero-activity countdown, the host may send one authenticated, best-effort cache advisory. The guest agent asynchronously writes `1` to `/proc/sys/vm/drop_caches`, which releases clean page cache only. Do not sync, compact, evict dirty data, or schedule periodic cache drops. Observation, wake and the idle-stop fence never wait for this operation. A failed or overlapping request is not retried and cannot certify idle. In the [matched-readiness diagnostic pair](../measurements/stage6/baseline/reclaim.md), host growth fell by 131 MiB and worker footprint by 188 MiB. Another busy-host comparison did not reproduce the host saving. This justifies testing the policy, not claiming acceptance. Qualify cold and warm wake, `docker info`, and the first build after idle on the production candidate. Do not add zram without demonstrated anonymous pressure and improved real workloads.

For every capacity/runtime change, test cold and warm wake, concurrent builds, both builder drivers, Compose, Testcontainers, foreign-architecture containers, privileged/Docker-in-Docker workflows, and shutdown. Record OOMs, memory pressure, swap/thrashing, and build latency. A smaller metric does not excuse a broken workflow.

Sources: `internal/local/config/effective.go:11`; `internal/local/daemon/host.go:800-835`; `internal/host/vmm/{run.go,symbols.go}`; `internal/guest/dockerproxy/build_history.go`; [pinned libkrun reporting contract](https://github.com/containers/libkrun/blob/c4d283c233bc0ae1993c289ec2a1b4da2242f1f8/include/libkrun.h#L1071-L1102); [Linux drop-caches documentation](https://docs.kernel.org/admin-guide/sysctl/vm.html#drop-caches).

## H4. Phase B procedure and candidates

Inventory exact packages, versions, dependency closure, files, and enabled/activated units from the built parent image. Distinguish build-container tools from guest contents. Verify the actual boot state before claiming service savings.

After H1 passes, make one removal or mask per trial. If dependencies make a group inseparable, list every package but attribute the measured effect to the group. Never claim independent savings for each member of a combined removal. Do not use an unexplained `autoremove` batch.

Measure compressed bytes of `root.ext4` alone using a fixed version of `gzip -n -9`, with pipeline failures propagated. Record logical root bytes and actual release archive bytes separately. Use identical compression across parent and candidate. Run reproducibility checks for both guest architectures. Rebuild without concurrent physical measurements.

Repeat H2 and boot timing for each candidate. Compare a matched unchanged control when needed. Keep a change only for demonstrated memory/boot improvement or an explicitly stated compressed-size benefit without regression. Revert regressions. Record effects within noise as inconclusive. Compare the final combined image against the original baseline for interactions.

Initial candidates are inventoried unused docs/locales, unused emulator files outside the supported target pairs, verified unused modules, and base utilities proven unnecessary. Preserve licenses and required diagnostics. Inspect apt/man maintenance timers only when present and active. Check trim's sparse-space return before proposing a trim mask. A dormant or absent unit has no measured memory benefit.

Keep systemd, journald, device discovery, required drivers, networking, packet filtering, AppArmor, CA certificates, ext4/overlay tools, Docker/containerd, Compose, CLI, Buildx, `procps`, and supported foreign-architecture emulation by default. Buildx is part of live idle evidence. Existing getty masks are baseline, not new Phase B savings. Preserve read-only root, persistent `/etc` and `/var`, data disk behavior, and the amd64 shutdown hook.

Run affected dependency tests for each change. Before promotion, run all supported Docker/security/lifecycle workflows and explicit root upgrade from the previous image with populated data and edited/deleted `/etc` files.

Sources: `PROMPT.md:47-59,185`; `images/Dockerfile:83-118`; `images/guest/etc/systemd/system/`; `images/initramfs/init`; `tasks/image/`; decision 0008 G2/G15.

## H5. Phase B decision record

Keep one entry per package, unit, or documented inseparable file/package group. A proposed trial is not an accepted result. Use this record format, with links to immutable evidence:

```yaml
id: PB-001
status: proposed # measured-keep, measured-revert, inconclusive
arch: arm64
parent: { commit: ..., image_sha256: ..., manifest_sha256: ... }
trial: { commit: ..., image_sha256: ..., manifest_sha256: ... }
action: { kind: package-remove, name: ..., version: ... }
dependencies_removed: []
reason_safe: ...
inventory_and_unit_state: ...
compression: { tool: gzip, version: ..., flags: "-n -9" }
root_logical_bytes: { before: ..., after: ... }
root_compressed_bytes: { before: ..., after: ..., delta: ... }
archive_bytes: { before: ..., after: ... }
boot_to_info_ms: { before: [], after: [] }
cli_info_ms: { before: [], after: [] }
accepted_to_ready_ms: { before: [], after: [] }
memory:
  before_json: ...
  after_json: ...
  before_deltas_bytes: []
  after_deltas_bytes: []
  before_median_bytes: ...
  after_median_bytes: ...
  before_range_bytes: ...
  after_range_bytes: ...
  target_met: ...
  hard_limit_met: ...
workflows: []
reproducibility: ...
artifacts: []
verdict_and_reason: ...
```

Record an exact mask path for a unit action and every member for grouped actions. Also record harness/config/platform provenance required by H1-H2. Do not copy arm64 runtime results into amd64 rows or invent Linux arm64 runtime results while deferred.

Sources: `PROMPT.md:59,267`; decisions 0001 Stage 6 and 0008 G15.

## H6. Release contents and GoReleaser layout

Ship only `darwin/arm64`, `linux/amd64`, and `linux/arm64`. Every extracted archive has this layout, without a required wrapper directory:

```text
bin/sbxr
libexec/sbxr/kernel
libexec/sbxr/initramfs.cpio
libexec/sbxr/root.ext4
libexec/sbxr/manifest.json
libexec/sbxr/libkrun.1.dylib       # Darwin only
libexec/sbxr/sbxr-keychain-helper # Darwin only
libexec/sbxr/libkrun.so.1          # Linux only
```

Darwin and Linux arm64 use the arm64 guest image. Linux amd64 uses the amd64 image. Keep the external kernel path and no libkrunfw. K1 supersedes the original Ubuntu kernel choice. All payload files are regular staged files, not links into a development cache.

Retain this `.goreleaser.yaml` build/archive/signing configuration. Keep the existing changelog, annotated-tag release header, prerelease handling, and dependency-tag exclusion outside this excerpt:

```yaml
version: 2
project_name: sbxr
builds:
  - id: sbxr-darwin
    main: ./cmd/sbxr
    binary: bin/sbxr
    env: [CGO_ENABLED=0]
    goos: [darwin]
    goarch: [arm64]
    flags: [-trimpath]
    ldflags: ["-s -w -X main.version={{ .Version }}"]
  - id: sbxr-linux
    main: ./cmd/sbxr
    binary: bin/sbxr
    env: [CGO_ENABLED=0]
    goos: [linux]
    goarch: [amd64, arm64]
    flags: [-trimpath]
    ldflags: ["-s -w -X main.version={{ .Version }}"]
binary_signs:
  - id: darwin-adhoc
    cmd: packaging/sign-darwin
    args: ["${artifact}"]
    artifacts: binary
    ids: [sbxr-darwin]
    output: false
archives:
  - ids: [sbxr-darwin, sbxr-linux]
    formats: [tar.gz]
    name_template: "{{ .ProjectName }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}"
    files:
      - src: "bin/release-payloads/{{ .Os }}-{{ .Arch }}/libexec/sbxr/*"
        dst: libexec/sbxr
        strip_parent: true
checksum:
  name_template: checksums.txt
```

Test actual archive member paths, permissions, target architecture, digests, absence of unsafe links/path traversal, and completeness. A YAML check does not prove preservation of `bin/`. Inspect native library dependencies and deployment/glibc floors. Reject cache/build paths and unshipped dependencies. Resolve executable symlinks before locating the sibling library directory. No environment library override or PATH lookup is permitted.

Sources: `PROMPT.md:39-45,227-231`; `.goreleaser.yaml`; `tasks/deps/prepare-release`; `scripts/libkrun/{build.sh,check.sh}`.

## H7. Signing and exact-artifact promotion

On Linux release CI, sign only the final Darwin main executable through `packaging/sign-darwin`, using `rcodesign sign --entitlements-xml-file packaging/entitlements.plist` with ad hoc identity and `com.apple.security.hypervisor=true`. Sign before archive/checksum creation. Keep the pinned, already signed libkrun bundle and helper unchanged. Verify libkrun is `MH_BUNDLE` with no `LC_ID_DYLIB` or `LC_RPATH` and only approved absolute system dependencies. See [decision 0011](0011-libkrun-macos-bundle.md).

Split candidate assembly from publication. Build and hash a candidate once, retain its provenance and artifacts, collect H8-H11 evidence keyed by archive digest, then promote those same bytes. Do not rebuild or re-sign after approval. Formula URLs and hashes refer to the promoted archive. Reject lightweight tags. Keep write credentials only in the approved promotion job, never in pull-request execution.

If native macOS ad hoc assembly is approved after a demonstrated Linux-signing blocker, create a separate candidate and rerun all gates. It is not evidence that Linux `rcodesign` passed. No paid signing, Developer ID, notarization, provisioning, certificate enrollment, or helper trust broadening is introduced.

Sources: `PROMPT.md:177,231`; `packaging/sign-darwin`; `packaging/entitlements.plist`; `.github/workflows/release.yml`; `scripts/release.sh`; decision 0007 F13.

## H8. Apple Silicon archive boot gate

After VM-lock handoff, the authorized integration owner tests the exact Linux-produced, Linux-`rcodesign`-signed archive on physical Apple Silicon. Verify its SHA-256 against the trusted candidate record before extraction. Use a new user-owned prefix and isolated test account/service state, not the user's active daemon.

Record OS/hardware, archive and installed binary/dylib/helper digests, native signature validity, hypervisor entitlement, loader metadata, and quarantine state. A hosted signature inspection or `--version` is insufficient. Use the installed production binary and user unit to run init/doctor, a real cold `docker info`, a real container, shutdown, and cleanup. Select file CA and file credential fixtures explicitly. Do not contact the login keychain.

Test normal download/launch behavior and report any quarantine block. Only with explicit owner approval may the tester remove quarantine from the specific digest-verified disposable installation. Record that as a separate trusted-artifact boot result, not a successful normal download experience. Never disable Gatekeeper globally, silently strip quarantine in an installer, or re-sign on the target to make this candidate pass.

The gate remains open until the unchanged archive boots. A failure names whether the blocker is quarantine, signature, entitlement, loader, image, or VM behavior. Do not label an untested hypothesis as the cause.

Sources: `PROMPT.md:177,228-231`; decision 0007 F13; `packaging/README.md`; `packaging/sign-darwin`.

## H9. Homebrew, Linux tarball, and helper identity

The macOS formula uses the versioned Darwin arm64 archive URL and published SHA-256, declares macOS/arm64 requirements, and installs both directories with `prefix.install "bin", "libexec"`. Use a user-owned Homebrew installation. No `sudo`, daemon-starting postinstall hook, keychain operation, or silent quarantine removal belongs in installation.

Render the helper's expected digest from the central `mise.toml` pin. Verify it after staging, archive extraction, installation, relocation, and upgrade. Test the real Homebrew machinery, including any Mach-O processing. If it changes helper bytes, block promotion rather than update the expected digest to match. Avoid bottles or relocation paths that re-sign the artifacts.

Routine daemon releases retain the independently pinned final helper artifact. Qualify cold upgrade from a named previous keg, with a daemon restart and the old keg removed. Use disposable hosted macOS accounts/keychains for native authorization tests. Every process accessing keychain items must set same-process `SecKeychainSetUserInteractionAllowed(false)` and the per-query UI-fail option. Locked or approval-required access fails without prompts. Never touch the login keychain or broaden item ACLs.

A necessary helper identity change is an announced owner-managed transition under decision 0007 F13. Do not retain a vulnerable helper to avoid migration. File-source recovery is explicit, never automatic.

Linux users verify the matching archive and extract it under a trusted user-owned prefix, then add its `bin` directory to PATH. Document existing `/dev/kvm` access as a prerequisite. Installation does not alter privileges. Linux archives contain no macOS helper. Both Linux architectures receive static checks now, but only amd64 receives runtime verification in Stage 6.

Sources: `packaging/homebrew/sbxr.rb.tmpl`; `tasks/keychain-helper`; `mise.toml:32-34`; `PROMPT.md:18,100,105,228-231`; decision 0007 F3/F13.

## H10. Executable quickstart

Add `mise run test:quickstart` accepting a verified release archive as input. Extract into a fresh private prefix. Use its unmodified production binary, never a development rebuild or `sbxr_e2e` replacement. The document is the command source.

Add stable step metadata outside executable fences: foreground, managed background, second terminal, expected denial, and explicit alternatives. Parse and execute the exact fence bodies. Reject unclassified commands, empty selection, and uncovered required steps. Update the document itself for any necessary noninteractive flags or supported fixture variables.

Document the full installation layout and both distribution paths. Run init, doctor, host creation, explicit Docker context, `sbxr env`, status/config inspection, loopback port publication, denied egress, dry-run, narrow allow, successful retry, file credential resolution, and cleanup. Verify Docker's current context remains unchanged in a clean shell.

Supervise foreground nginx as a tracked background process, wait for real readiness with a deadline, run the second-terminal step, and stop it before host removal. Use the documented `--yes` cleanup alternative. Keep shell state for the `eval` example and clear it for independent context checks.

Use real pinned images in a local mirror and a real HTTPS server on a non-loopback address. Any endpoint/port variable or mirror setup used by the test must be a documented supported configuration. Preserve TLS verification and exact policy rules. Assert the expected destination and policy denial, not merely a nonzero exit. Assert dry-run leaves config unchanged, then exact allow succeeds. Do not pre-allow the denied endpoint or weaken fixed denies.

Use isolated `HOME`, XDG paths, Docker config, runtime, and a real isolated user service. New physical-Mac tests use file CA storage and the documented synthetic mode-0600 file credential. Verify no secret reaches CLI/log/audit output. Collect sanitized logs on failure. Always clean processes, service, hosts, contexts, sockets, ports, and the temporary install without replacing the original error.

Keep a public-registry/internet smoke separate from this hermetic release gate.

Sources: `docs/quickstart.md`; `PROMPT.md:142-151,252-267`; `tasks/test-e2e`; `e2e/harness_test.go`.

## H11. Verification matrix and completion

Run `mise run ci` before completion. Keep compile/lint coverage for all three targets and real tests without mocks, automatic retries, empty selections, or unexpected skips.

Order runtime qualification: local macOS arm64 first, then hosted Linux amd64 after an authorized push. Do not run Linux arm64 VM/e2e verification in Stage 6, including Lima. Its full pass follows Stage 6 under the coordinator. Image building for arm64 is not runtime qualification.

**Amendment (coordinator, 2026-11-30):** This order applies to qualifying code changes. For release candidates, run hosted exact-archive checks at assembly and collect the physical Apple Silicon boot receipt for the same Darwin archive digest checked at assembly. Promotion requires both hosted and physical receipts. Their order does not change the bytes promoted.

Hosted checks cover image reproducibility, archive layout/checksums/ABI, helper identity, signature metadata, and installed upgrade. Hosted Linux amd64 also runs real KVM VM/e2e and exact-archive quickstart. Hosted macOS runs isolated no-UI keychain and Homebrew installation/upgrade checks, not a claimed HVF boot. Physical quiet-host measurement and exact Apple Silicon boot retain separate evidence.

Complete Stage 6 only when H1-H10 pass on the required current platforms. Report deferred Linux arm64 runtime honestly. A full product claim also requires closure of pre-existing fixed requirements, including opt-in shares, rather than silently ignoring configured functionality.

Sources: `PROMPT.md:19-23,250-267`; decision 0001 Q7; decision 0008 G15; decision 0007 F13.

## User decisions

- **Q1, Homebrew tap:** local tap only. CI and local tests render the formula into a temporary local tap and run install and upgrade from it, including the helper-bytes upgrade check. Stage 6 creates no GitHub repository and publishes nothing. The formula is written for a future `albertsko/homebrew-tap` with formula `sbxr`. Publishing needs separate owner approval at the first release.
- **Q2, signing fallback:** if the exact Linux `rcodesign` candidate fails the Apple Silicon boot gate, and the failure is attributed and a focused Linux-signing repair is not viable, release assembly may move to a macOS ad hoc signing job (`PROMPT.md:177`). Build a new candidate, keep helper and dylib bytes, and rerun every exact-artifact gate. No paid signing.

## Guest kernel (user decision, 2026-11-30)

### K1. Scope and specification

Use a vanilla kernel.org Linux 6.18.65 guest kernel with libkrunfw-style config seeds plus sbxr requirements. Keep libkrun 1.19.8, `krun_set_kernel`, patch `0002`, the external sbxr initramfs, ext4 root/data disks, systemd, Docker packages, Ubuntu userspace, and the current firewall backend. Do not ship a libkrunfw dylib or import fork patches. TSI remains off. Keep implicit vsock disabled and only explicit sbxr vsock bindings.

Replace `PROMPT.md:227` with:

> - Use a pinned kernel.org longterm guest kernel, initially Linux 6.18.65, configured from pinned libkrunfw config seeds plus sbxr's boot, Docker, and security requirements. Build it in a separate reproducible workflow and publish pinned kernel and corresponding-source release assets in this repository. Boot it through libkrun's external kernel support (`krun_set_kernel`), using a raw arm64 `Image` or amd64 ELF `vmlinux`, sbxr's external initramfs, and the existing ext4 disks. Do not ship libkrunfw or enable TSI. Keep Docker and Ubuntu userspace unchanged. Record the source, config, release pins, and platform acceptance evidence in a decision record.

Record this as an approved superseding choice for `docs/decisions/0001-stage1-plan.md` and H6. Do not rewrite historical spike evidence as if it used this kernel. Do not change `PROMPT.md:232,242-249`, host library lookup, signing policy, or the guest/host trust boundary.

### K2. Source and seed verification

Pin these inputs, without resolving "latest" during builds:

- Linux version `6.18.65`, source `https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.18.65.tar.xz`, compressed SHA-256 `c92606f956f09dc50b5a0e2af9e86763fce27ada1647de97f8d1ac8cfc95801d`.
- Detached signature `https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.18.65.tar.sign`. Verify it over the decompressed tar with `gpgv`, a dedicated checked-in keyring, and an independently authenticated allowed maintainer fingerprint. Use pipeline failure propagation. Verify the compressed hash separately before extraction. A matching downloaded checksum list is not a signature check.
- Config seed repository `https://github.com/smol-machines/libkrunfw`, commit `216959180aca9b7c56125d48a121ae91f0b77d03`.
- `config-libkrunfw_aarch64`, SHA-256 `fdc28a7fb373f4f2d62b61e868384f50148af50a18a0e2d0d854f2023eeb7fa0`.
- `config-libkrunfw_x86_64`, SHA-256 `cf45631778a1950f5301e653906f606daea2828f228106733aae9693580e5ed8`.

The two reports independently hashed the source download but did not verify its OpenPGP signature. Signature verification is a pin-admission gate, not a completed fact. The fork's Makefile selects 6.18.60, but its config headers still name arm64 6.12.87 and x86 6.6.59. Use the exact seeds as inputs, not as resolved 6.18 configs.

Check stable updates weekly, review a pin update at least monthly, and expedite relevant security fixes. Each update requires reviewed config changes, reproducible artifacts, and the supported runtime gates. Never replace published bytes at an existing release revision.

Sources: [signature procedure](https://www.kernel.org/signature.html), [release feed](https://www.kernel.org/releases.json), [longterm table](https://www.kernel.org/category/releases.html), and the pinned seed repository.

### K3. Common config requirements

Apply a shared fragment and per-arch fragments to the pinned seeds. In the lists below every word is a `CONFIG_` symbol required to resolve to `y`, unless K4 or K5 gives another value. These are final assertions, not just text appended before Kconfig. Hidden selected symbols need their dependencies enabled. Preserve other seed values unless a reviewed normalization diff or K5 overrides them. Do not perform a separate broad feature prune.

**Boot and services:** Support the external uncompressed `newc` initramfs, early mounts, systemd, normal executable formats, and kernel inspection.

```text
BLK_DEV_INITRD BINFMT_ELF BINFMT_SCRIPT DEVTMPFS DEVTMPFS_MOUNT
PROC_FS SYSFS TMPFS TMPFS_XATTR TMPFS_POSIX_ACL UNIX98_PTYS
FILE_LOCKING INOTIFY_USER FANOTIFY FHANDLE EPOLL SIGNALFD TIMERFD EVENTFD
SMP FUTEX MEMBARRIER MULTIUSER PRINTK TTY POSIX_TIMERS
CONFIGFS_FS IKCONFIG IKCONFIG_PROC
```

**Storage:** Preserve ext4 ACLs, xattrs, file capabilities, overlay whiteouts, and Docker/containerd's ext4-backed storage. Keep loop and FUSE compatibility. Retaining virtio-fs capability does not change sbxr's root or store transport.

```text
BLOCK EXT4_FS EXT4_FS_POSIX_ACL EXT4_FS_SECURITY JBD2 FS_POSIX_ACL
OVERLAY_FS BLK_DEV_LOOP FUSE_FS VIRTIO_FS
```

**Devices:** Require MMIO block/network/console, entropy, stream vsock, and balloon free-page reporting. Do not confuse compiling reporting with negotiating it.

```text
VIRTIO VIRTIO_MMIO VIRTIO_MMIO_CMDLINE_DEVICES
VIRTIO_BLK VIRTIO_NET VIRTIO_CONSOLE HW_RANDOM HW_RANDOM_VIRTIO
VSOCKETS VIRTIO_VSOCKETS VIRTIO_VSOCKETS_COMMON VIRTIO_BALLOON PAGE_REPORTING
```

**Namespaces and resource controls:** Preserve privileged and nested Docker workflows, user namespaces, seccomp, foreign-architecture binfmt registration, unified cgroup controllers, and BPF device enforcement. Legacy-named controller symbols do not authorize mounting cgroup v1.

```text
NAMESPACES UTS_NS IPC_NS USER_NS PID_NS NET_NS TIME_NS
POSIX_MQUEUE SYSVIPC KEYS SECCOMP SECCOMP_FILTER BINFMT_MISC
CGROUPS CGROUP_SCHED FAIR_GROUP_SCHED CFS_BANDWIDTH CPUSETS MEMCG
CGROUP_PIDS BLK_CGROUP BLK_DEV_THROTTLING CGROUP_BPF BPF BPF_SYSCALL
BPF_JIT BPF_UNPRIV_DEFAULT_OFF CGROUP_CPUACCT CGROUP_DEVICE CGROUP_FREEZER
CGROUP_PERF PERF_EVENTS CGROUP_HUGETLB HUGETLBFS PSI
```

**Confinement and hardening:** Keep actual AppArmor enforcement, policy introspection, audit, and available architecture mitigations. BPF device controls do not require adding BPF as an LSM.

```text
SECURITY SECURITYFS SECURITY_NETWORK SECURITY_PATH
SECURITY_APPARMOR SECURITY_APPARMOR_HASH SECURITY_APPARMOR_INTROSPECT_POLICY
DEFAULT_SECURITY_APPARMOR SECURITY_LANDLOCK SECURITY_YAMA AUDIT AUDITSYSCALL
HARDENED_USERCOPY FORTIFY_SOURCE STACKPROTECTOR STACKPROTECTOR_STRONG
STRICT_KERNEL_RWX CPU_MITIGATIONS RANDOMIZE_BASE
```

Set `LSM="landlock,yama,apparmor"`. Capability hooks remain present. Do not use `apparmor=0`, `mitigations=off`, an alternate primary LSM, unconfined ordinary containers, or a global policy relaxation to repair compatibility. Confirm effective KASLR with the existing direct loader rather than promising entropy from `RANDOMIZE_BASE=y`.

**KASLR finding (coordinator, 2026-11-30).** `TestKernelLayoutRandomization` boots three fresh guests and compares salted in-guest digests of the virtual kernel text base (`/proc/kallsyms`) and the physical kernel code base (start of the `/proc/iomem` "Kernel code" range). No address leaves the guest and `kptr_restrict` is unchanged. On macOS arm64 with `6.18.65-sbxr.1` and libkrun `sbxr.5`, neither base varied (one distinct value each across three boots), and the guest reports KASLR as disabled at boot. The Ubuntu `7.0.0-44.44-generic` baseline, measured with the same test at `d9dcbc3` and libkrun `sbxr.4`, gave the same result, so this is not a regression. Receipts: [`docs/measurements/stage6/kaslr/`](../measurements/stage6/kaslr/README.md). The unchanged direct loader supplies no randomization seed on arm64 and skips the x86 decompressor randomization on amd64. On Linux amd64 with `6.18.65-sbxr.2`, the hosted KVM VM run 46536456171 at `07b6e65` gave the same result: neither base varied across three boots. `RANDOMIZE_BASE=y` and all mitigation settings stay. Release acceptance: Stage 6 and `v0.1.0` ship without effective KASLR. The coordinator accepts this under the maintainer's delegation, because it matches the previous kernel and no `PROMPT.md` Security rule depends on it. Documentation must not claim KASLR. Follow-up options, outside Stage 6: arm64, a libkrun patch that writes `/chosen/kaslr-seed` and `rng-seed` into the guest device tree; amd64, loader-side randomization of the ELF load address.

**Network foundations:** Preserve Docker bridge networking, per-bridge conntrack zones, IPv4/IPv6, and ordinary privileged network compatibility. XFRM availability is compatibility only, not certification of encrypted Swarm.

```text
NET UNIX PACKET INET IPV6 NETDEVICES VETH BRIDGE BRIDGE_NETFILTER
BRIDGE_VLAN_FILTERING VLAN_8021Q VXLAN TUN DUMMY
IP_MULTIPLE_TABLES IPV6_MULTIPLE_TABLES INET_DIAG XFRM XFRM_USER
NETFILTER NETFILTER_ADVANCED NETFILTER_NETLINK NETFILTER_INGRESS NETFILTER_EGRESS
NF_CONNTRACK NF_CONNTRACK_MARK NF_CONNTRACK_ZONES
NF_NAT NF_NAT_MASQUERADE NF_NAT_REDIRECT
```

**nftables and iptables-nft:** Keep the installed alternatives and Docker firewall backend. `NFT_COMPAT` bridges the xtables extensions. Counter expressions are part of nft core, not a nonexistent `NFT_COUNTER` option.

```text
NF_TABLES NF_TABLES_INET NF_TABLES_IPV4 NF_TABLES_IPV6 NF_TABLES_NETDEV NF_TABLES_BRIDGE
NFT_COMPAT NFT_CT NFT_MASQ NFT_NAT NFT_REDIR
NFT_REJECT NFT_REJECT_INET NFT_REJECT_IPV4 NFT_REJECT_IPV6
NFT_FIB NFT_FIB_INET NFT_FIB_IPV4 NFT_FIB_IPV6 NFT_FWD_NETDEV NFT_NUMGEN
NFT_LOG NFT_LIMIT
```

**xtables and legacy compatibility:** Include Docker's conntrack, MASQUERADE, addrtype, NAT, and zone assignment extensions. Both the shared and per-family legacy guards are required on 6.18.

```text
NETFILTER_XTABLES NETFILTER_XTABLES_LEGACY
NETFILTER_XT_MARK NETFILTER_XT_CONNMARK NETFILTER_XT_NAT
NETFILTER_XT_TARGET_CT NETFILTER_XT_TARGET_MASQUERADE NETFILTER_XT_TARGET_REDIRECT
NETFILTER_XT_TARGET_CHECKSUM NETFILTER_XT_TARGET_LOG NETFILTER_XT_TARGET_NFLOG
NETFILTER_XT_MATCH_ADDRTYPE NETFILTER_XT_MATCH_CONNTRACK NETFILTER_XT_MATCH_COMMENT
NETFILTER_XT_MATCH_LIMIT NETFILTER_XT_MATCH_MULTIPORT NETFILTER_XT_MATCH_PHYSDEV
NETFILTER_XT_MATCH_STATE NETFILTER_XT_MATCH_STATISTIC NETFILTER_XT_MATCH_IPVS
NETFILTER_XT_SET
IP_NF_IPTABLES IP_NF_IPTABLES_LEGACY IP_NF_FILTER IP_NF_MANGLE IP_NF_RAW IP_NF_NAT
IP_NF_TARGET_MASQUERADE IP_NF_TARGET_REDIRECT IP_NF_TARGET_REJECT
IP6_NF_IPTABLES IP6_NF_IPTABLES_LEGACY IP6_NF_FILTER IP6_NF_MANGLE IP6_NF_RAW IP6_NF_NAT
IP6_NF_TARGET_MASQUERADE IP6_NF_TARGET_REJECT
```

**IP sets and basic service compatibility:** Keep the full small IP set family and basic IPVS TCP/UDP round-robin support, including IPv6 and conntrack. This covers the Moby IPVS match check without claiming tested Swarm routing.

```text
IP_SET IP_SET_BITMAP_IP IP_SET_BITMAP_IPMAC IP_SET_BITMAP_PORT
IP_SET_HASH_IP IP_SET_HASH_IPMARK IP_SET_HASH_IPPORT IP_SET_HASH_IPPORTIP
IP_SET_HASH_IPPORTNET IP_SET_HASH_IPMAC IP_SET_HASH_MAC IP_SET_HASH_NETPORTNET
IP_SET_HASH_NET IP_SET_HASH_NETNET IP_SET_HASH_NETPORT IP_SET_HASH_NETIFACE IP_SET_LIST_SET
IP_VS IP_VS_IPV6 IP_VS_NFCT IP_VS_PROTO_TCP IP_VS_PROTO_UDP IP_VS_RR
```

Sources: `images/Dockerfile:94-114,181-204`, `images/initramfs/init`, `images/README.md:55-96`, `tasks/test-vm:146-155`, `e2e/e2e_test.go:498-808`, `e2e/egress_test.go:473-515`, and Linux `net/netfilter/Kconfig`, `net/{ipv4,ipv6}/netfilter/Kconfig`, `security/Kconfig`, `drivers/virtio/Kconfig`.

### K4. Architecture requirements

**K3 amendment (2026-11-30, revision `sbxr.2`):** In [hosted amd64 VM run 46494378208](https://github.com/albertsko/sbxr/actions/runs/46494378208), `systemd-sysctl.service` failed because the seed enabled `BASE_SMALL`. The kernel rejected Ubuntu's `kernel.pid_max=4194304` with `Invalid argument`. Require `BASE_SMALL` off (it may be absent on arm64). Require `KALLSYMS` for symbolized oops reports and the virtual-base layout check, without enabling `KALLSYMS_ALL`. Match arm64's log buffer shift (16), optional SLUB debugging support, verbose BUG reports and early memory checks. Keep the existing mitigation and confinement settings.

**arm64:** Seed `config-libkrunfw_aarch64`, Kbuild `ARCH=arm64`, target `Image`, output `arch/arm64/boot/Image`. Require the following built in:

```text
ARM64 ARM64_4K_PAGES ARM64_VA_BITS_48 OF ARM_PSCI_FW ARM_ARCH_TIMER
ARM_GIC ARM_GIC_V3 SERIAL_AMBA_PL011 SERIAL_AMBA_PL011_CONSOLE
```

Keep 4 KiB pages. Do not depend on EFI boot, change to a 16 KiB guest, add PCI as a boot dependency, or import Apple-specific fork patches. Preserve supported seed timer/RTC/PTP settings and current hvc0 behavior.

**amd64:** Seed `config-libkrunfw_x86_64`, Kbuild `ARCH=x86`, target/output `vmlinux`. Require:

```text
X86_64 HYPERVISOR_GUEST KVM_GUEST PARAVIRT RELOCATABLE PVH ACPI
PCI VIRTIO_PCI SERIO SERIO_I8042 SERIAL_8250 SERIAL_8250_CONSOLE
MITIGATION_PAGE_TABLE_ISOLATION MITIGATION_RETPOLINE MITIGATION_RETHUNK
LEGACY_VSYSCALL_XONLY
```

Set `PHYSICAL_START=0x1000000` and `PHYSICAL_ALIGN=0x1000000`. Retain MMIO enumeration and the existing i8042 reset fixture. Keep other supported default CPU mitigations. Do not enable legacy native vsyscall emulation to satisfy an advisory.

Validate the emitted arm64 header, magic, endianness, `text_offset`, `image_size`, file bounds, and fit in guest RAM. Validate x86 little-endian `ET_EXEC`, `EM_X86_64`, every `PT_LOAD` bound/address/size, physical entry mapping into executable loaded bytes, and non-overlap with boot/initrd ranges. Do not simply compare the entry with virtual addresses. Boot with the unchanged loader after static checks.

Sources: [libkrun 1.19.8 loader](https://github.com/containers/libkrun/blob/v1.19.8/src/vmm/src/builder.rs#L1174), `patches/libkrun/0002-stream-arm64-raw-kernel.patch`, Linux `arch/arm64/kernel/head.S`, `arch/x86/kernel/vmlinux.lds.S`, and `arch/x86/Kconfig`.

### K5. Exclusions, normalization, and modules

Set these values explicitly on both arches, where the symbol exists for that architecture:

```text
CONFIG_MODULES=n
CONFIG_INITRAMFS_SOURCE=""
CONFIG_LOCALVERSION="-sbxr.1"
CONFIG_LOCALVERSION_AUTO=n
CONFIG_DEBUG_INFO_NONE=y
CONFIG_DEBUG_INFO_BTF=n
CONFIG_DEVMEM=n
CONFIG_KEXEC=n
CONFIG_KEXEC_FILE=n
CONFIG_PREEMPT_RT=n
CONFIG_EROFS_FS=n
CONFIG_MEMCG_V1=n
CONFIG_CGROUP_DMEM=n
CONFIG_CGROUP_MISC=n
CONFIG_DEFAULT_SECURITY_DAC=n
CONFIG_SECURITY_SELINUX=n
CONFIG_SECURITY_APPARMOR_DEBUG=n
CONFIG_OVERLAY_FS_INDEX=n
CONFIG_OVERLAY_FS_REDIRECT_DIR=n
CONFIG_OVERLAY_FS_REDIRECT_ALWAYS_FOLLOW=n
CONFIG_OVERLAY_FS_METACOPY=n
CONFIG_OVERLAY_FS_XINO_AUTO=n
CONFIG_OVERLAY_FS_NFS_EXPORT=n
```

Reasons: no module ABI/tree; no embedded root archive; deterministic release identity; no boot-payload debug data; no devmem or alternate-kernel execution facility; no RT requirement; no EROFS store change; unified cgroups; one intended primary LSM without debugging; and explicit conservative overlay defaults matching the existing initramfs flags. Disable built-in command-line overrides. Uncompressed cpio needs no added `RD_*` decoder.

Remove fork-only seed entries `TSI`, `ARM64_ACTLR_STATE`, `ARM64_MEMORY_MODEL_CONTROL`, and `CAN_VIRTIO_CAN`. Do not add their patches. Require no TSI symbol in the final vanilla config. Treat disappeared `MEMCG_KMEM`, `BLK_MQ_VIRTIO`, and old x86 mitigation names as migrations to reviewed current behavior, not missing drivers. Do not assert nonexistent `NFT_COUNTER`, `NETFILTER_XT_MATCH_SET`, or `DEVPTS_MULTIPLE_INSTANCES`.

Archive original seeds, `listnewconfig` before normalization, untouched-seed resolutions, candidate resolutions, and `scripts/diffconfig` comparisons. Fail on any unresolved mandatory value or any final `=m`. Review newly selected dependencies and compiler-derived features. The requested fragment is not the final config.

Keep Kbuild-generated `modules.builtin` and `modules.builtin.modinfo`. Install them under `/usr/lib/modules/<kernelrelease>/` and retain the outer `kernel.modules.builtin` inventory. Generate any required builtin kmod indexes with the existing userspace tools, with tested lookups. Do not ship `.ko` files. Keep `kmod` and other Ubuntu userspace packages unchanged except the removed Ubuntu kernel packages. A supported workload must not need arbitrary guest module loading. A newly discovered requirement blocks promotion until its builtin implementation is reviewed.

Sources: Linux `fs/overlayfs/Kconfig`, `init/Kconfig`, `security/Kconfig`, `scripts/Makefile.vmlinux:99-124`, and `scripts/Makefile.modinst:33-39`.

### K6. Build and reproducibility

Add `.github/workflows/guest-kernel.yml` and `scripts/guest-kernel/`, following the separation of `.github/workflows/libkrun.yml` and `scripts/libkrun/`. Use a Linux amd64 LLVM/Clang/LLD builder for native amd64 and cross arm64. Pin the complete built builder OCI digest, exact tool versions, base digest, and package snapshot in a checked-in recipe. A pinned base with floating package installs is insufficient.

Verify and stage inputs before network-disabled builds. Use fixed source/output paths `/src` and `/build`, out-of-tree builds, and:

```text
LLVM=1
LC_ALL=C
TZ=UTC
SOURCE_DATE_EPOCH=<committed numeric kernel release epoch>
KBUILD_BUILD_TIMESTAMP=<fixed UTC rendering of that epoch>
KBUILD_BUILD_USER=sbxr
KBUILD_BUILD_HOST=builder
KBUILD_BUILD_VERSION=1
KCONFIG_NOTIMESTAMP=1
```

Use `umask 022`, fixed prefix maps where needed, and the same exported architecture/toolchain on every Kbuild invocation. Keep the Ubuntu image epoch separate. Do not admit a release until the numeric epoch and builder digest are populated and reviewed.

Merge fragments, resolve `olddefconfig`, assert K3-K5, then build `Image` or `vmlinux`. Obtain the release from `make -s ... kernelrelease`, not string slicing. Keep linked amd64 ELF without post-link transformation in revision 1. Export `kernel`, `kernel.config`, `System.map`, builtin metadata, and a manifest with format, arch, release, source/seed/config/builder identities and file hashes.

Build twice in separate clean containers. Compare every shipped member and the deterministic archive byte-for-byte. Normalize archive member ordering, ownership, permissions, mtime, and gzip headers (`gzip -n`). Record compiler/linker versions. Do not disable mitigations to fix reproducibility.

Source: [Linux reproducible-build guidance](https://docs.kernel.org/kbuild/reproducible-builds.html).

**Amendment (coordinator, 2026-11-30):** Build each release kernel natively on its target runner architecture with its pinned builder to avoid cross-toolchain differences. Cross builds are only for labeled local previews. Both native builder OCI archives reproduced byte for byte on hosted runners in [run 46434663523](https://github.com/albertsko/sbxr/actions/runs/46434663523).

### K7. Release, pins, and corresponding source

**Amendment (2026-11-30):** Revision `sbxr.2` supersedes `sbxr.1` for the K3 fix above. Use `CONFIG_LOCALVERSION="-sbxr.2"` and a new annotated tag `guest-kernel-v6.18.65-sbxr.2`. Keep the published `sbxr.1` assets and corresponding source unchanged. Pin the verified `sbxr.2` binary and source digests together after publication, not in the tagged producer commit.

Use annotated tag `guest-kernel-v6.18.65-sbxr.1` and assets:

```text
sbxr-kernel-v6.18.65-sbxr.1-linux-arm64.tar.gz
sbxr-kernel-v6.18.65-sbxr.1-linux-amd64.tar.gz
sbxr-kernel-v6.18.65-sbxr.1-source.tar.gz
SHA256SUMS
```

Each binary archive contains K6's outputs plus license/notices. Publish provenance attestations for binary and source digests. Use read-only build jobs and a separately guarded attester/publisher. Verify workflow/repository/ref identity and download bytes before pinning. Never overwrite a revision.

Pin version, revision, upstream URL/hash, seed commit/hashes, builder digest, kernel epoch, release tag, source archive digest, and both architecture archive digests in `mise.toml`. The consumer selects by guest target architecture, verifies the committed archive hash before extraction, rejects unsafe paths/types and unexpected members, and validates member hashes/config identity/format. Same-origin `SHA256SUMS` alone is not the trust root.

The source companion must contain the exact complete Linux source, license/notices, all applied patches (none initially), seeds, fragments, resolved configs, and scripts/instructions controlling compilation and installation, with lock metadata. Provide equivalent source access beside each kernel release and downstream sbxr binary distribution. Include a durable source URL/tag/hash and GPL notice in installed/release notices and Homebrew distribution metadata. Preserve matching source wherever historical binaries remain available. Do not substitute a link to today's upstream tree or an expiring CI artifact. Check Homebrew/bottle redistribution arrangements against this requirement before release.

Sources: `scripts/libkrun/release.sh`, `.github/workflows/libkrun.yml`, and [GPLv2 section 3](https://www.gnu.org/licenses/old-licenses/gpl-2.0.html#section3).

**Amendment (coordinator, 2026-11-30):** Keep the per-target builder pins `KERNEL_BUILDER_AMD64` and `KERNEL_BUILDER_ARM64` in [`mise.toml`](../../mise.toml). Each kernel archive reproduced across independent [branch run 46446701129](https://github.com/albertsko/sbxr/actions/runs/46446701129) and [tag run 46464935140](https://github.com/albertsko/sbxr/actions/runs/46464935140), with identical `SHA256SUMS`.

### K8. Image integration

Remove `UBUNTU_KERNEL_*` inputs and Ubuntu `linux-image`/`linux-modules` fetching/install stages from `images/Dockerfile`. Keep Ubuntu snapshot, Docker, systemd, AppArmor, firewall tools, qemu static emulators and `F` registrations unchanged. Do not remove `kmod`, add firmware/headers, or prune other userspace in this experiment.

Have `tasks/image/build` fetch and verify the selected release, then pass a read-only named BuildKit context containing validated inputs. Key the cache on target arch, archive digest, and all existing image inputs. Stage atomically. Remove release-name slicing. Copy the kernel and builtin metadata from that context.

Remove module resolver/decompressor arguments, `load.list`, and the `insmod` loop from `images/initramfs/`. Preserve deterministic cpio, static BusyBox, `/dev/console`, mount order, serial/disk identity checks, ext4 fsck/blank-data safeguards, overlay flags, and `switch_root`. Remove `images/kernel/extract.py` after moving useful raw/ELF validation into the producer scripts and updating tests.

Keep runtime names `kernel`, `initramfs.cpio`, and `root.ext4`, and existing `raw`/`elf` mapping. Keep `packages.tsv` as genuine sorted `dpkg-query` output, without a fictitious kernel package. Keep the six existing image hash members, including `kernel.modules.builtin`; checksum any new sidecars too. Add explicit manifest fields for kernel release, source version/hash, revision, archive digest, payload digest, and resolved config digest. Document the schema before producer/consumer work diverges.

Make guest diagnostics read `/proc/config.gz` first. Update archive checks, image reproducibility checks, source notices, and installation documentation. Audit occurrences of `UBUNTU_KERNEL_*`, `linux-image`, `linux-modules`, `KERNEL_RELEASE`, `.uname`, `vmlinuz`, `/boot/config-`, and `kernel.modules.builtin`. A generic metadata-derived `kernel_release` is valid. Leave VMM ABI, loader patch, signing implementation, store paths, and disk format unchanged.

Sources: `images/Dockerfile:66-114,165-211`, `images/initramfs/build.py:21-70,132-170`, `tasks/image/build:18-67,210-270`, `tasks/measure/guest-probe.sh`, and `packaging/check-archives.py`.

### K9. Functional and security acceptance

Pin/vendor Moby's `contrib/check-config.sh` by commit and hash, preferably matched to the installed Docker release. Run against the final config statically and inside the booted guest. Parse required and selected optional results. Its exit status alone is not acceptance.

Require the generally necessary checks, including namespaces, keys, bridge/veth, v4/v6 filtering/NAT, xtables/IPVS match, POSIX queues, and cgroup BPF. Require optional userns, seccomp/filter, quotas/throttling, ext4 ACL/security, AppArmor, overlayfs, nft expressions, and live cgroup v2 `cpu`, `cpuset`, `io`, `memory`, `pids`. Document non-required advisory checks for v1 network controllers, SELinux, old vsyscall emulation, SCTP, untested encrypted Swarm, macvlan/ipvlan, FTP/TFTP helpers, and alternate storage backends. Do not weaken hardening to make advisory output green.

Prove fresh and existing data boot, matching `uname -r`, hvc0 logs, ext4/overlay mounts, clean shutdown/reboot, time correction, entropy, explicit stream vsock, and negotiated free-page reporting. Check actual AppArmor profile loading and denial for ordinary containers, seccomp enforcement, cgroup limits, builtin kmod lookups, and unexpected systemd failures. Compare Ubuntu policy/parser feature expectations. Missing confinement is a blocker, not permission to run ordinary containers unconfined.

Run real Docker bridge DNS/NAT, published ports, ingress isolation, allowed and denied egress, Docker/BuildKit builds, Compose, Testcontainers cleanup, and privileged workflows. Add explicit privileged Docker-in-Docker build/network/publish coverage and an opposite-architecture executable/container with checked binfmt `F` registration. Use pinned local-mirror inputs. Existing privileged egress tests are not a DinD test.

Keep host-side denials effective against guest-root route changes, host-network listeners, and vsock probes. No test may enable TSI, implicit vsock, direct host networking, or bypass host admission to repair the kernel.

Sources: [Moby checker](https://github.com/moby/moby/blob/master/contrib/check-config.sh), `internal/host/guestproxytest/vm_test.go`, `e2e/e2e_test.go`, `e2e/egress_test.go`, and `PROMPT.md:232,244-258`.

### K10. Measurement and promotion

Before changing the kernel pin, capture the existing Ubuntu baseline. Compare the candidate using the same physical host, libkrun/helper digest, VM capacity, Ubuntu userspace, Docker versions, and data-state procedure. Do not combine kernel replacement with capacity tuning or rootfs slimming.

Record raw kernel size, amd64 `PT_LOAD` file/memory totals, archive size, initramfs/rootfs size, cold fresh-data and persisted-data start-to-successful-`docker info`, plus guest/slab/cache and reporting diagnostics. Use `mise run test:measure` for acceptance and `mise run measure:diagnose reclaim` separately for attribution. Do not use the experimental `kernel-stream` dylib for this comparison.

Apply H2 unchanged: at least three quiet paired off/on samples, physical system-wide growth, median strictly below 576 MiB, the 384 MiB target reported, range and raw counters retained, and failure receipts preserved. Boot-time improvement is an observation, not a promised threshold. A smaller kernel alone is not evidence of lower idle growth.

Verification order is local macOS arm64, then hosted Linux amd64 after the coordinator's commit/push. Linux arm64 code/artifacts must compile, lint, and pass static checks, but runtime verification is deferred until after Stage 6. Run `mise run ci` before considering implementation complete. Final Stage 6 exact-archive gates still apply to the resulting product release.

User decision: replace the Ubuntu guest kernel with a libkrunfw-style kernel: vanilla kernel.org longterm 6.18.65 (newest longterm on kernel.org on 2026-11-30), config seeded from libkrunfw plus reviewed sbxr overrides, built in a separate workflow, published as a pinned release asset, and booted through `krun_set_kernel` with sbxr's initramfs and ext4 disks as before. Docker and the Ubuntu userspace are unchanged. This supersedes the Ubuntu kernel rule in `PROMPT.md:227`.

### Quiet macOS arm64 gate at `ef18259` (2026-11-30)

With production libkrun `sbxr.5` and kernel `6.18.65-sbxr.1`, [three off/on pairs](../measurements/stage6/gate-ef18259/g1/stage5-measurements.json) measured 503.9, 437.0 and 483.3 MiB of system-wide growth. The median was 483.3 MiB and the range was 66.9 MiB. The median passed the previous 512 MiB limit but missed the 384 MiB target. Round the median up to the next multiple of 64 MiB and add 64 MiB: `512 + 64 = 576 MiB`, below the approved 1024 MiB ceiling. This supersedes the original 512 MiB hard limit. Growth must be strictly below 576 MiB. Continue reporting the 384 MiB target.

In a [separate boot](../measurements/stage6/gate-ef18259/latency/test.log.gz) in the same exclusive window, cold/warm wake to ready took 2.502/2.706 s, `docker info` took 2.587/2.746 s, and the first build after idle took 203/176 ms.

K10 used the same host binary, helper and libkrun for the [Ubuntu](../measurements/stage6/gate-ef18259/k10-old/kernel.json) and [candidate](../measurements/stage6/gate-ef18259/k10-new/kernel.json) images. Raw kernel bytes fell from 72,744,960 to 16,050,184. Fresh boot to `docker info` was 7.265/2.463 s (one observation each), and persisted boots were 2.664/2.665 s versus 2.663/2.662 s. The [rerun comparator](../measurements/stage6/gate-ef18259/k10-compare.log) accepted the controls after counting the [Ubuntu kernel packages and dependencies](https://launchpad.net/ubuntu/+source/linux/7.0.0-44.44) as the kernel change. The [baseline inventory](../measurements/stage6/gate-ef18259/k10-old/packages.tsv) includes `linux-image-*`, `linux-modules-*`, `linux-main-modules-*`, `linux-base` and `wireless-regdb`. Other package differences still invalidate the controls. The old image failed the then-current 512 MiB limit. The candidate passed. The observed medians (628.0/494.1 MiB) differ by less than the candidate's 173.3 MiB range. These runs do not establish a kernel-only memory or latency benefit.
