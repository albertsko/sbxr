# 0001: Stage 1 implementation plan

Status: accepted. The user approved all recommendations on 2026-11-28 (see Decisions).

The kernel choice below records the Stage 1 spike. [Decision 0009, K1-K10](0009-stage6-contracts.md#guest-kernel-user-decision-2026-11-30) supersedes that choice for Stage 6. It retains the same external kernel loader, initramfs and disks. The spike evidence is for the Ubuntu kernel, not the replacement.

`PROMPT.md` is the specification. This record fixes the technical choices that the specification leaves open, the order of work, and the gates that must pass before dependent work starts.

## Choices

| Area             | Choice                                                                                                                                                                                                                                                                                                                     | Confidence | Rejected alternative                                                                                                                                                           |
| ---------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| VMM              | libkrun `v1.19.8`, loaded with `purego` from `libexec/sbxr/`, all `krun_*` symbols bound from one struct (typed bindings adapted from nerdbox v0.2.7).                                                                                                                                                                     | high       | nerdbox runtime, cgo                                                                                                                                                           |
| libkrun patch    | One patch in `patches/libkrun/` that disables the `KRUNFW` initializer lookup of libkrunfw by bare file name. Changing `krun_set_kernel` is too late, because the lookup runs during `krun_create_ctx`.                                                                                                                    | high       | Preloading libkrunfw by absolute path (smolvm still falls back to a bare-name lookup)                                                                                          |
| Kernel           | Ubuntu 26.04 kernel through `krun_set_kernel`, extracted at image build time (arm64 EFI zboot to raw `Image`, amd64 bzImage to ELF), plus our own initramfs. Booted on macOS arm64 and Linux arm64 KVM in spikes.                                                                                                          | high       | Stock libkrunfw 5.x (no external initramfs, no legacy iptables), smolvm's libkrun 2.x and libkrunfw forks                                                                      |
| Initramfs        | Reproducible `newc` archive with static BusyBox and a short init: load `overlay` and its dependencies, mount root read-only and the data disk, overlay `/etc` and `/var`, bind Docker and containerd stores to ext4, then `switch_root` to systemd. Never reformat an unknown or corrupt disk.                             | medium     | initramfs-tools, a Go init                                                                                                                                                     |
| Root image       | `ubuntu:26.04@sha256:...`, `apt --snapshot`, Docker `resolute` packages including `docker-ce-cli`, CA bootstrap for snapshot TLS, `mke2fs -d` with libarchive. CI compares two independent uncached builds of the final ext4 image.                                                                                        | medium     | Comparing only layer hashes                                                                                                                                                    |
| `/etc` upgrade   | Overlayfs entry-level override: edits, metadata changes, deletions (whiteouts), and opaque directories survive. Untouched files get new defaults. No semantic three-way merge.                                                                                                                                             | medium     | A merge tool                                                                                                                                                                   |
| Network stack    | Direct gVisor netstack (`gvisor.dev/gvisor@v0.0.0-20261008000517-3b87f090dbda`), one per host VM, in the daemon. Ethernet frames over a libkrun unix socket backend. IP MTU 1500, no offloads. Every guest flow passes one policy gate before any physical-host dial.                                                      | high       | gvisor-tap-vsock v0.9.1: its constructor always installs host-dialing TCP/UDP forwarders, DNS, DHCP, and is IPv4-only. Reusing only its codec does not justify the dependency. |
| Crash recovery   | A descriptor-only custodian process per host VM keeps the daemon-side datagram socket open while the daemon is down and hands it to an authenticated new daemon over `SCM_RIGHTS`. It holds no policy or secrets. `sbxr __vm` stays libkrun-only. A frame-aware stream guardian is the fallback if datagram custody fails. | medium     | Recreating the socket path (libkrun disables the backend), putting network logic in `__vm`                                                                                     |
| DNS              | `github.com/miekg/dns v1.1.73` behind an adapter. macOS resolvers through `SCDynamicStore` with purego, Linux `/etc/resolv.conf`.                                                                                                                                                                                          | medium     | Writing a DNS codec                                                                                                                                                            |
| Keychain         | macOS: Security.framework through purego in a small killable helper. Linux: Secret Service over `godbus/dbus/v5`, never calling unlock or prompt methods.                                                                                                                                                                  | medium     | `zalando/go-keyring` (can prompt)                                                                                                                                              |
| Guest protocol   | Versioned, standard-library-only `internal/proto/guestapi` over explicit vsock ports. Control and bulk streams are separate connections (nerdbox pattern).                                                                                                                                                                 | medium     | One multiplexed connection                                                                                                                                                     |
| Docker API proxy | Guest `net/http/httputil` reverse proxy plus explicit tunnels for legacy hijacked `attach` and `exec`. Changes only `ContainerCreate`. Port bindings use a typed admission call to the daemon. The daemon enforces loopback and port policy.                                                                               | medium     | A host-side Docker request parser                                                                                                                                              |
| Config           | `go.yaml.in/yaml/v4 v4.0.0` nodes, typed decode with known-field checks, explicit walk that rejects anchors, aliases, and tags, `invopop/jsonschema` with `FieldNameTag: "yaml"`.                                                                                                                                          | high       | Map-based layers                                                                                                                                                               |
| CLI              | cobra behind one `charm.land/fang/v2` wrapper in `cmd/` with a plain cobra fallback, `charm.land/lipgloss/v2`, `colorprofile`.                                                                                                                                                                                             | high       | none                                                                                                                                                                           |
| Units            | systemd: `Type=exec`, `Restart=on-failure`, `KillMode=process`, finite `TimeoutStopSec`. launchd: `KeepAlive={SuccessfulExit:false}`, `AbandonProcessGroup=true`, positive `ExitTimeOut`. Proven only by the installed-unit gate G4.                                                                                       | medium     | Relying on `Restart=` alone                                                                                                                                                    |
| Memory metric    | macOS: `vm_stat` parsed with the htop 3.5.3 Mem-used formula. Linux: `MemTotal - MemAvailable`. Gate on the median of repeated paired VM-off and idle VM-on samples.                                                                                                                                                       | medium     | RES, `phys_footprint`                                                                                                                                                          |

## Stages

Each stage splits into lanes. Each lane is one implementer in its own worktree and branch with exclusive file ownership. A merge implementer merges the lanes in the stated order and runs `mise run ci`. The first stage branches from `stage1/sbxr`; each later stage branches from the merged result of the previous one.

Shared files: the foundation lane owns `go.mod`, `go.sum`, and `.golangci.yml` in Stage 0. From Stage 1 the delivery lane owns `mise.toml` and `mise.lock`. Other lanes add only their own delimited `[env]` block in `mise.toml` and list new Go modules in their report. The merge implementer resolves these files.

### Stage 0: foundations and artifacts (parallel)

1. **foundation**: `internal/assert`, `internal/logging`, `.golangci.yml` (depguard boundaries, forbidigo, sloglint settings), lint fixtures, enumer tool directive. Gate G0.
2. **libkrun**: `patches/libkrun/`, `scripts/libkrun/`, `.github/workflows/libkrun.yml`. Builds patched `v1.19.8` per target with checks (symbols, glibc floor, macOS deployment target, no libkrunfw lookup), `SHA256SUMS`, attestations. Gate G1.
3. **image**: `images/rootfs/`, `images/kernel/`, `images/initramfs/`, `tasks/image/`. Reproducible root image, extracted kernel, matching modules, initramfs, for arm64 and amd64.

### Stage 1: boot milestone

1. **vmm**: `internal/host/vmm/`, `sbxr __vm` entry, custodian in `internal/host/fdkeeper/`.
2. **guest**: `cmd/sbxr-guest/`, `internal/guest/agent/`, `internal/proto/guestapi/`, guest systemd units.
3. **link**: `internal/host/network/link/` (gVisor stack, framing, closed and active states).
4. **delivery**: `mise.toml` pins, `tasks/deps`, `tasks/build` with `libexec/sbxr/`, `.goreleaser.yaml` (3 targets), macOS signing with the hypervisor entitlement.
5. **config**: `internal/local/config/`, `schemas/`.

Gates: G2 boot, G3 recovery, G5 hosted KVM. Demo: `sbxr __vm` boots systemd and `docker info` on macOS arm64, Linux amd64, and Linux arm64.

### Stage 2: Docker context milestone

Lanes: daemon and units (`internal/local/daemon/`, `internal/proto/api/`), CLI (`cmd/sbxr/`, `internal/local/cli/`), Docker endpoint (`internal/local/dockerctx/`, `internal/local/dockerapi/`), Docker API proxy (`internal/guest/dockerproxy/`), published ports (`internal/host/network/publish/`), e2e harness and CI (`e2e/`, workflows). Gates: G4 installed-unit recovery, Docker workflows, port tests.

The component contracts are recorded in [0004](0004-stage2-contracts.md). Merge-time service ownership, Docker stream closure, port reconciliation, hermetic mirror, and hosted-gate decisions are recorded in [0005](0005-stage2-decisions.md).

### Stage 3: egress milestone

Lanes: policy and classifier (`internal/host/egress/{policy,classify}/`), resolver (`internal/host/network/resolver/`, `internal/platform/*/dnsconfig/`), audit (`internal/host/audit/`), flows (`internal/host/network/flows/`). Gate: bypass tests from `PROMPT.md`.

### Stage 4: credentials milestone

Lanes: CA and key stores (`internal/host/ca/`, `internal/platform/*/secretstore/`), credential sources (`internal/host/creds/`), TLS interception (`internal/host/egress/intercept/`), container trust (`internal/guest/dockerproxy/trust/`). Gate: no-prompt keychain tests, H1 and H2 injection, CA isolation.

### Stage 5: idle and wake milestone

Lanes: idle (`internal/local/idle/`), network continuity and clock sync (`internal/host/network/continuity/`). Gate: every idle activity keeps the host VM up, one shared wake.

### Stage 6: Phase B and release

Phase A memory and wake baseline, then root image stripping with measured effects, Homebrew tap, quickstart e2e, docs.

## Gates

- **G0** foundation: `mise run ci`. An assertion in an HTTP handler exits 70 in a subprocess and writes the crash file. Every boundary rule fails on a fixture.
- **G1** loader: patched libraries on all targets. With a same-name canary libkrunfw in CWD and loader search paths, no firmware open or constructor runs.
- **G2** boot: exact artifacts on macOS arm64, Linux amd64 KVM, Linux arm64 KVM: systemd PID 1, read-only root, persistent data disk, distinct machine IDs, `docker info`, run, build.
- **G3** recovery: `kill -9` of the network owner under traffic. Unchanged guest boot ID, no egress while detached, fresh allowed connections after handover.
- **G4** installed units: G3 through the real launchd and systemd units, plus intentional stop and uninstall leave no processes.
- **G5** hosted KVM: a real boot on GitHub `ubuntu-latest`.

## Decisions

The user approved these on 2026-11-28.

- **Q1** The per-host-VM custodian process is allowed. It holds only the network descriptor, no policy or secrets.
- **Q2** Patched libkrun artifacts use immutable build revision tags. The first release is `libkrun-v1.19.8-sbxr.1`. A published tag is never overwritten.
- **Q3** Credential recipients are trusted services that do not echo tokens back. sbxr guarantees that it never places real secrets or private CA keys in the guest, in guest-visible errors, or in its logs.
- **Q4** CA key backup exclusion covers Time Machine and named Linux tools. The docs describe how to exclude the state directory from other tools.
- **Q5** Config writes revalidate the path chain, file identity, and content just before the atomic rename, and refuse on any change. The docs state that a concurrent external editor can still race the final rename. Path security rules are unchanged.
- **Q6** The fixed deny for "ports that other host VMs publish" covers those loopback endpoints and their local aliases.
- **Q7** Real-VM tests run on GitHub hosted `ubuntu-latest` (Linux amd64 with KVM), on this Mac (macOS arm64), and in one Lima VM with nested virtualization (Linux arm64 KVM). At most one Lima instance runs at a time.
  - Verification order for every stage: macOS arm64 locally first, then Linux amd64 in hosted CI after the push.
  - Linux arm64 verification is deferred (user decision, 2026-11-29). It runs once, after the Stage 1 product implementation (Stages 1 to 6 of this plan) is complete, as one full pass of every gate in `sbxr-linux`. Until then, stages are done when macOS arm64 and hosted Linux amd64 pass. Linux arm64 code must still compile and lint in `mise run ci`. Stages 2 and 3 already passed some Linux arm64 gates: Stage 2 passed all of them, and Stage 3 passed every gate except `test:e2e`, which was stopped while test-timing fixes were in progress.
  - `sbxr-linux` stays running as the BuildKit endpoint for `mise run image:build`. On a Mac without a local Docker engine, create the shared builder once against the Lima socket, with the same GC configuration that `tasks/image/build` writes: `docker buildx create --name sbxr-image-gc1 --driver docker-container --driver-opt "image=$BUILDKIT_IMAGE" --buildkitd-config <file> unix://$HOME/.lima/sbxr-linux/sock/docker.sock`. Without the GC limit, the builder cache filled the 116 GiB Lima disk in one day (2026-11-29). `tasks/image/build` also keeps only the four newest image cache entries plus any entry used in the last two hours.
  - Hosted `ubuntu-24.04-arm` runners have no KVM. A probe run on 2026-11-29 found no `/dev/kvm` on a Neoverse-N2 Azure VM with kernel `7.0.0-1020-azure`, even after `modprobe kvm`. Linux arm64 therefore runs in the Lima instance `sbxr-linux`.
  - `sbxr-linux` is the single Linux arm64 verification VM. It uses the Apple Virtualization framework (`vmType: vz`) with nested virtualization, and gets half of the Mac's CPUs and memory (6 CPUs and 12 GiB on the 12-CPU, 24 GiB development Mac).
- **Q8** sbxr files no external issues. Each libkrun patch links to a decision record in `docs/decisions/` instead of an upstream issue.
