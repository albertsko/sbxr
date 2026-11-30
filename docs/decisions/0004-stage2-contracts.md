# 0004: Stage 2 contracts (Docker context milestone)

Status: accepted. Stage 2 lanes build against these contracts. Contract 0003 still applies.

## D1. CLI to daemon

- JSON-RPC 2.0 over the unix socket `<runtime dir>/daemon.sock`, mode `0600`, in the `0700` runtime directory. One JSON object per line, bounded line length. The daemon checks the peer UID.
- Types live in `internal/proto/api` (standard library only). Stage 2 methods:

| Method                     | Purpose                                                                                                                                                                    |
| -------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `Daemon.Status`            | Version, PID, uptime, host VM summaries                                                                                                                                    |
| `Host.Create`              | Create a host VM: write `hosts/<name>.yaml`, create the data disk and CA directory placeholder, create the Docker context. The first host VM becomes `default_host`.       |
| `Host.List`, `Host.Status` | State (`stopped`, `starting`, `running`, `stopping`, `failed`), config status (`applied`, `rejected`, `pending restart`), published ports, resident memory of VM processes |
| `Host.Start`, `Host.Stop`  | Explicit start and stop                                                                                                                                                    |
| `Host.Remove`              | Stop, remove the Docker context, data disk, and state. Keep nothing.                                                                                                       |
| `Host.Use`                 | Set `default_host` in `config.yaml`                                                                                                                                        |
| `Config.Write`             | Apply a validated config change with optional dry run (returns a unified diff)                                                                                             |
| `Config.Status`            | Per host VM: applied, rejected (with error), or waiting for restart                                                                                                        |
| `Daemon.Stop`              | Intentional stop: stop all host VMs, then exit                                                                                                                             |

- `Host.Shell` is the one streaming method: after a successful response, the same connection carries the raw guest shell stream (contract 0003 C4 shell framing), relayed by the daemon to the guest agent. The CLI never connects to VM sockets itself.
- Errors use JSON-RPC error objects with a stable `data.code` string that the CLI maps to documented exit codes.
- The CLI changes state only through daemon calls. One exception: `sbxr init` writes the daemon user unit before a daemon exists.
- Every unix socket path sbxr creates fits the platform limit (104 bytes on macOS, 108 on Linux, including the trailing NUL). sbxr checks the length before it binds and fails with an error that names the path. `sbxr doctor` reports it too.

## D2. Daemon processes and state

- One daemon per user, started by the installed unit or on demand by the CLI. A lock file in the runtime directory prevents a second daemon.
- Per host VM the daemon runs `sbxr __netkeep` (custodian), `sbxr __vm` (libkrun), and inside the daemon itself the network owner (`internal/host/network` stack) and the Docker endpoint.
- State on disk under `<state dir>/hosts/<name>/`: `data.img` (sparse), `vm.json` (process identities: PID, process start time, executable path, generation, boot session), console log, journal export on failure. Writes are atomic (temporary file, then rename).
- Adoption after a daemon restart: verify each process identity from `vm.json` (PID plus start time plus executable), authenticate to the custodian, take the network descriptor, keep egress closed until the effective config validates. A PID alone is never enough. Open guest connections reset during a daemon restart. The user docs say so.
- The daemon restarts a crashed `sbxr __vm` or `sbxr __netkeep` process for a host VM that should be running, with backoff, and records the failure in `Host.Status`.
- Unit lifetime (gate G4): host VMs survive a daemon crash within the same login session (launchd and systemd restart the daemon, which adopts them). An intentional `Daemon.Stop`, unit stop, or uninstall stops all host VMs. Tests prove both through the installed unit on macOS and Linux.

## D3. Docker endpoint

- The physical-host Docker endpoint for host VM `<name>` is `unix://<runtime dir>/hosts/<name>/docker.sock`, owned by the daemon. It stays open while the host VM is stopped.
- The Docker context is `sbxr-<name>` with that endpoint. sbxr never runs `docker context use`.
- Each accepted connection is relayed byte for byte to the host side of vsock port 2375 (`<runtime dir>/vms/<name>/docker.sock`, contract 0003 C4). If the host VM is stopped, the daemon starts it and the connection waits. Start and stop decisions are serialized per host VM.

## D4. Guest Docker API proxy

- `dockerd` listens only on the private socket `/run/sbxr/dockerd.sock` (systemd drop-in). The proxy owns `/var/run/docker.sock` and listens on vsock port 2375.
- The proxy forwards every request unchanged, except `ContainerCreate` (Stage 2: port bindings; Stage 4 adds CA trust). It supports hijacked and upgraded connections (`attach`, `exec`, BuildKit sessions) and streaming.
- Port bindings: for each binding, the proxy rewrites any host IP to empty (guest wildcard) and warns in the response `Warnings` when the request named a non-loopback host IP. It asks the daemon to admit the bindings (D5), writes the admitted host ports into the request, forwards it, then commits or aborts the admission. On `ContainerDelete` and on the container `destroy` event it releases the admission.

## D5. Port admission (guest to host)

- The guest agent's proxy calls the daemon over vsock port 1025 (`host.sock`) with guestapi frames. Types live in `internal/proto/guestapi`:

| Call              | Content                                                                                        |
| ----------------- | ---------------------------------------------------------------------------------------------- |
| `Ports.Admit`     | Request ID, list of `{protocol (tcp or udp), container port, requested host port (0 for any)}` |
| `Ports.Commit`    | Request ID, container ID                                                                       |
| `Ports.Abort`     | Request ID                                                                                     |
| `Ports.Release`   | Container ID                                                                                   |
| `Ports.Reconcile` | Full set of container IDs that still exist in dockerd                                          |

- The daemon enforces `ports.allow` (default `1024-65535`) and `ports.deny`, binds `127.0.0.1:<port>` and best-effort `[::1]:<port>` before answering, and answers with the bound ports or a Docker-style error message. A conflict or a denied port is an error. The daemon never binds a wildcard address.
- The guest host port equals the physical host port, so `docker inspect` shows the real port. The daemon relays each accepted physical connection into the guest at `10.200.0.2:<port>` through that host VM's network stack. It never dials through the physical host network or another host VM's stack.
- `Ports.Reconcile` atomically releases committed admissions whose container ID is absent from the request and leaves pending admissions unchanged. The guest proxy calls it on startup and after each Docker events-stream reconnect.
- Guest input is untrusted. Guest root can call `Ports.*` directly. That is allowed: the daemon policy is the control.

## D6. Interim egress (until Stage 3)

- The network owner dials only destinations inside the host VM's `egress.allow` IP ranges and outside `egress.deny`, never physical-host loopback or ports other host VMs publish. Domain rules and presets need the Stage 3 resolver, so the Stage 2 resolver refuses every query.
- Hermetic tests use a registry mirror on a non-loopback physical-host address, given by IP in `registry_mirrors`, plus a matching `egress.allow` range.

## D7. End-to-end tests

- `e2e/` is a separate Go module. It drives the real `sbxr` binary, the `docker` CLI, Compose, and `testcontainers-go` with an isolated `XDG_*` environment and a dedicated host VM name.
- After the suite, no host VMs, processes, sockets, or Docker contexts remain. A leftover is a failure.
