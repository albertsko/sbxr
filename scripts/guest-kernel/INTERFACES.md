# Guest kernel interface inventory

The per-architecture `config/*.defconfig` files are the only configuration seeds.
The common and architecture `.config` assertion files below are requirements on the resolved result, not merged inputs.
Candidates explicitly exclude virtio-fs. FUSE remains builtin for BuildKit, and historical archive checks
do not require the new exclusion.

`build.sh` resolves the config and `sbxr-build kernel-config` checks every entry in `config/common.config` and the guest architecture fragment against the final Kconfig result. A userspace tool being installed does not prove its kernel protocol handler is available. Check this inventory when guest code, systemd, Docker or initramfs changes.

| Guest interface                         | Kernel requirements and consumer                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| --------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Private Docker socket inventory         | `NET`, `UNIX`, `UNIX_DIAG`. See socket inventory below.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| Guest control and Docker proxy          | `VSOCKETS`, `VIRTIO_VSOCKETS`, `VIRTIO_VSOCKETS_COMMON` and virtio MMIO. The [agent](../../internal/guest/agent/vsock_linux.go) and [host client](../../internal/guest/hostclient/vsock_linux.go) open stream `AF_VSOCK` sockets. Socket send/receive, shutdown, peer names and poll use the same transport. The [Docker proxy service](../../internal/guest/bootfiles/run/systemd/system/sbxr-docker-proxy.service) also uses Unix sockets.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| Guest agent process and scope lifecycle | [`unit_baseline_linux.go`](../../internal/guest/agent/unit_baseline_linux.go) uses mount namespaces (`NAMESPACES`, `CLONE_NEWNS`), recursive private/bind mounts and ext4 `statfs`. [`pty_linux.go`](../../internal/guest/agent/pty_linux.go) uses `TTY`, `UNIX98_PTYS`, devpts, PTY unlock/number and window-size ioctls. [`observer_epoch.go`](../../internal/guest/agent/observer_epoch.go) uses `FILE_LOCKING`. [`server.go`](../../internal/guest/agent/server.go) consumes `PROC_FS`, `PROC_SYSCTL` and `SYSCTL`. [`clock_linux.go`](../../internal/guest/agent/clock_linux.go) uses boot/realtime clocks. [`shell_scopes.go`](../../internal/guest/agent/shell_scopes.go), [`unit_watch.go`](../../internal/guest/agent/unit_watch.go) and [`build_executor.go`](../../internal/guest/agent/build_executor.go) inspect cgroup v2 (`CGROUPS`). Generic clock, mount, signal, exec and netlink core syscalls have no separate per-call enable switches. |
| Boot, storage and units                 | [`internal/guest/boot`](../../internal/guest/boot) reads proc cmdline and sysfs block attributes, mounts proc, sysfs, devtmpfs, ext4 root/data and overlay, binds ext4 stores and runs init. [`cmd/sbxr-guest/dockerd.go`](../../cmd/sbxr-guest/dockerd.go) reads `/proc/cmdline`. Require `BLK_DEV_INITRD`, `BINFMT_ELF`, `BINFMT_SCRIPT`, `BLOCK`, `VIRTIO_BLK`, `EXT4_FS`, `OVERLAY_FS`, POSIX ACLs and security xattrs. [`images/Dockerfile`](../../images/Dockerfile) installs the data-plane packages. `IKCONFIG_PROC` exposes the resolved kernel config. The [pinned systemd README](https://github.com/systemd/systemd/blob/v259.9/README) and guest sysinit units require autofs for the binfmt mount, `BINFMT_MISC` for QEMU registrations, tmpfs ACLs and xattrs, `FHANDLE`, `INOTIFY_USER`, `SIGNALFD`, `TIMERFD`, `EPOLL` and Unix sockets.                                                                                                    |
| Docker isolation and resource controls  | [Moby's pinned checker](https://github.com/moby/moby/blob/v29.10.1/contrib/check-config.sh) and [guest workload tests](../../e2e/e2e_test.go) cover namespaces including user, mount, PID, network, IPC and UTS; seccomp filters; keys; POSIX mqueue; cgroup2 CPU scheduling/quota, cpusets, memory, PIDs, blkio, BPF syscall/JIT and cgroup device enforcement. AppArmor must stay enabled and enforcing. `VETH`, bridge, overlay/ext4 and FUSE are built in for containerd, runc and BuildKit. Cgroup controller names and the Moby checker alone do not prove device policies are enforced at runtime.                                                                                                                                                                                                                                                                                                                                                    |

## Socket inventory

[`engine_peers_linux.go`](../../internal/guest/agent/engine_peers_linux.go) sends an `AF_UNIX`
`SOCK_DIAG_BY_FAMILY` dump to `NETLINK_SOCK_DIAG` and parses `unix_diag_msg`. It does not request `AF_INET`.
`INET_DIAG` is required separately for Internet sockets, not as a substitute for `UNIX_DIAG`.

## Docker networking

[`20-sbxr.network`](../../internal/guest/bootfiles/run/systemd/network/20-sbxr.network) configures IPv4 and IPv6 on `VIRTIO_NET`.
[Egress and port tests](../../e2e/egress_test.go) use Docker bridge/network and published ports.
The `nftables`, `xtables` and `IP sets and IPVS` sections of `common.config` enumerate nft inet/bridge tables,
conntrack/zones, NAT/masquerade/redirection, iptables-nft compatibility, IPv4/IPv6 legacy guards,
addrtype/conntrack/comment/IPVS matches, `IP_SET` families and veth/bridge netfilter.
VXLAN/IPVS compatibility is required. This does not claim a Swarm routing test.

## Memory reporting

libkrun virtio device configuration requires `VIRTIO_BALLOON` and `PAGE_REPORTING`.
Runtime probes must separately verify the guest negotiated the feature.

## Running-kernel acceptance

[`check.sh`](../../e2e/testdata/kernel/check.sh) checks a resolved config on Linux.
It retains Moby's generally necessary checks and advisory optional features, requires the guest's
selected features to be builtin (`=y`), requires `CONFIG_MODULES` disabled and rejects every `=m` assignment.
This includes ext4 with ACLs and security xattrs, `IKCONFIG_PROC` and `BINFMT_SCRIPT`.

[`TestKernelAcceptance`](../../internal/host/guestproxytest/kernel_vm_test.go) runs
[`accept.sh`](../../e2e/testdata/kernel/accept.sh) against the booted guest.
The test reads `/proc/config.gz`, not `/boot` metadata or a module inventory.
Runtime evidence covers a read-only ext4 root, overlay `/etc`, persistent ext4 data, `hvc0`,
the negotiated balloon reporting bit, live firewall operations, seccomp and AppArmor denial,
cgroup limits, foreign binaries and executable script entrypoints.
Nested Docker must build and run a container, reach it over a bridge and reach its published port.
Success emits `KERNEL_ACCEPTANCE=$(uname -r)`. No kmod operation is required.

## Shutdown compatibility

The production image retains the amd64 shutdown hook under `guest/`.
Remove it only after Actions Linux amd64 proves normal shutdown, idle shutdown and worker exit without it.
An arm64 Mac result does not establish amd64 behavior. See the release boot gates in
[CONTRIBUTING.md](../../CONTRIBUTING.md#releases).
