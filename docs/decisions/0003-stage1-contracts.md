# 0003: Stage 1 component contracts

Status: accepted. Lanes in Stage 1 build against these contracts in parallel. A lane that must change a contract reports it, and the coordinator updates this record.

## C1. Processes per host VM

- `sbxr __vm <config-file>`: runs only libkrun. It reads a JSON `vmm.Config` (C6) from a `0600` file, configures libkrun, and calls `krun_start_enter`. It holds no policy, secrets, or network logic.
- `sbxr __netkeep`: the custodian (decision 0001, Q1). It holds the daemon-side network descriptor (C2), never reads or writes frames, and hands the descriptor over `SCM_RIGHTS` on a private unix socket to an authenticated owner. Package `internal/host/fdkeeper`.
- The network owner (the daemon from Stage 2, a test harness in Stage 1) runs the userspace stack (C3) on the descriptor it receives.

## C2. Network wire

- The launcher creates `socketpair(AF_UNIX, SOCK_DGRAM)`. One end goes to `sbxr __vm` as an inherited descriptor and is attached with libkrun's unixgram backend by descriptor (no socket path). The other end goes to `sbxr __netkeep`.
- One datagram carries one Ethernet frame, without a header or magic bytes. No checksum or segmentation offloads are negotiated. Maximum frame size 1514 bytes (IP MTU 1500).
- Guest MAC `5a:94:ef:e4:0c:ee`. Gateway MAC `5a:94:ef:e4:0c:01`.

## C3. Guest addressing

| Item                 | IPv4            | IPv6              |
| -------------------- | --------------- | ----------------- |
| Guest address        | `10.200.0.2/24` | `fd00:5b58::2/64` |
| Gateway and resolver | `10.200.0.1`    | `fd00:5b58::1`    |

- The guest configures this statically with systemd-networkd, matching the guest MAC. No DHCP. MTU 1500.
- Constants live in `internal/proto/guestapi` so the stack and the guest share one source.

## C4. Vsock

- Implicit vsock is disabled (`krun_disable_implicit_vsock`). Only these ports exist. The host side of each is a unix socket in the host VM's run directory.

| Port | Direction                                              | Host socket   | Purpose                                                     |
| ---- | ------------------------------------------------------ | ------------- | ----------------------------------------------------------- |
| 1024 | physical host connects, guest agent listens            | `agent.sock`  | guestapi control and bulk streams                           |
| 1025 | guest agent connects, physical host listens            | `host.sock`   | guest-to-host calls (port admission, activity) from Stage 2 |
| 2375 | physical host connects, guest Docker API proxy listens | `docker.sock` | Docker API from Stage 2                                     |

- The run directory is `<runtime dir>/vms/<name>/`. Check that every socket path fits the platform limit (104 bytes on macOS, 108 on Linux, including the trailing NUL).

## C5. guestapi

- Package `internal/proto/guestapi`, standard library only, no logic.
- Each connection to port 1024 starts with a versioned hello frame that names the stream kind: `control` or a bulk kind (for example `shell`). Control and bulk traffic never share a connection.
- Frames are length-prefixed JSON (4-byte big-endian length, bounded maximum). Bulk streams switch to raw bytes after the hello.
- Stage 1 control calls: `Ping`, `Info` (guest boot ID, kernel release, systemd state, Docker readiness), `Shutdown`. Stage 1 bulk kind: `shell` (PTY with resize).

## C6. VMM options

`internal/host/vmm` takes a plain option struct, never config types:

```go
type Config struct {
	LibDir       string // absolute path to libexec/sbxr
	Kernel       string
	KernelFormat int    // from the image manifest: 0 raw (arm64), 1 ELF (amd64)
	Initramfs    string
	Cmdline      string
	CPUs         uint8
	MemoryMiB    uint32
	Disks        []Disk      // ID is the virtio-blk serial, see images/README.md
	NetFD        int         // inherited descriptor from C2, -1 for none
	MAC          string
	VsockPorts   []VsockPort // C4
	ConsolePath  string      // file that receives hvc0 output
}
```

The serialized form is JSON. Lanes may add fields, but they must report each one.

## C7. Install layout and paths

- `internal/host/layout` (delivery lane) finds `libexec/sbxr/` from the resolved executable path. It never searches `PATH` or reads library paths from the environment.
- `internal/local/paths` (config lane) resolves XDG config, state, cache, and runtime directories and checks socket path lengths.

## C8. Real-VM tests

- Real-VM tests use the build tag `vm`, so `go test ./...` never compiles them, and they never skip. `mise run test:vm` runs them.
- Real-VM tests run on macOS arm64 (this Mac), Linux arm64 KVM (the single Lima instance `sbxr-linux`), and Linux amd64 KVM (GitHub hosted `ubuntu-latest`).
