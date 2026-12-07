# Guest kernel interfaces

The [configuration validator](../../internal/build/kernel/config.go) checks the required built-in interfaces.
The [common configuration](config/common.config) and target fragments keep the selected kernel features.

- [Guest boot](../../internal/guest/boot) uses proc, sysfs, devtmpfs, ext4 and overlay mounts.
- [Guest transport](../../internal/guest/agent/vsock_linux.go) uses stream virtio-vsock sockets.
- [PTY support](../../internal/guest/agent/pty_linux.go) uses devpts and terminal size ioctls.
- [Guest clock](../../internal/guest/agent/clock_linux.go) uses boot and realtime clocks.
- [Network transport](../../internal/host/network/link.go) carries virtio network frames.

The legacy image and VM acceptance runner are retired. Replacement hardware shards must establish boot,
filesystem, networking and workload behavior on Linux KVM and physical Apple Silicon HVF.
Build and configuration checks alone do not establish that behavior.
