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

Require median growth strictly below 512 MiB, following "under" in `PROMPT.md`. Report whether it meets the 384 MiB target. Correct the current equality-accepting hard-limit comparison. Do not change the metric, redefine idle, or substitute configured memory, RSS, or footprint.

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

Darwin and Linux arm64 use the arm64 guest image. Linux amd64 uses the amd64 image. Keep the external Ubuntu kernel path and no libkrunfw. All payload files are regular staged files, not links into a development cache.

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

On Linux release CI, sign only the final Darwin main executable through `packaging/sign-darwin`, using `rcodesign sign --entitlements-xml-file packaging/entitlements.plist` with ad hoc identity and `com.apple.security.hypervisor=true`. Sign before archive/checksum creation. Keep the pinned, already signed dylib and helper unchanged. Verify the dylib's `@loader_path` install name and dependency closure.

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

Hosted checks cover image reproducibility, archive layout/checksums/ABI, helper identity, signature metadata, and installed upgrade. Hosted Linux amd64 also runs real KVM VM/e2e and exact-archive quickstart. Hosted macOS runs isolated no-UI keychain and Homebrew installation/upgrade checks, not a claimed HVF boot. Physical quiet-host measurement and exact Apple Silicon boot retain separate evidence.

Complete Stage 6 only when H1-H10 pass on the required current platforms. Report deferred Linux arm64 runtime honestly. A full product claim also requires closure of pre-existing fixed requirements, including opt-in shares, rather than silently ignoring configured functionality.

Sources: `PROMPT.md:19-23,250-267`; decision 0001 Q7; decision 0008 G15; decision 0007 F13.

## User decisions

- **Q1, Homebrew tap:** local tap only. CI and local tests render the formula into a temporary local tap and run install and upgrade from it, including the helper-bytes upgrade check. Stage 6 creates no GitHub repository and publishes nothing. The formula is written for a future `albertsko/homebrew-tap` with formula `sbxr`. Publishing needs separate owner approval at the first release.
- **Q2, signing fallback:** if the exact Linux `rcodesign` candidate fails the Apple Silicon boot gate, and the failure is attributed and a focused Linux-signing repair is not viable, release assembly may move to a macOS ad hoc signing job (`PROMPT.md:177`). Build a new candidate, keep helper and dylib bytes, and rerun every exact-artifact gate. No paid signing.
