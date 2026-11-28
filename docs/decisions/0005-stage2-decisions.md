# 0005: Stage 2 integration decisions

Status: accepted on 2026-11-28. This record supplements the Stage 2 contracts in decision 0004.

## Per-host service ownership

- Each host VM owns one network stack, one port publisher, one guest `host.sock` server, and one physical-host Docker endpoint.
- The publisher and `host.sock` server for a host VM share the same publisher instance. Port relays always dial through that host VM's network stack.
- The physical-host Docker endpoint remains available while the host VM is stopped. Its dial function serializes wake-up and connects to that host VM's vsock mapping.
- `sbxr host create` accepts a valid preexisting `hosts/<name>.yaml` only when no persisted VM state exists. It preserves the file bytes and uses that config for the first boot.

## Docker stream closure

libkrun maps `SHUT_WR` on the host Unix socket to a full guest-stream reset. The physical-host Docker endpoint therefore uses asymmetric relay behavior:

- Client EOF does not call `CloseWrite` toward libkrun. The endpoint continues reading guest output.
- A zero-length Unix-socket send distinguishes a physical client write half-close from a full close without adding stream bytes.
- A full physical client close closes the libkrun connection promptly.
- Guest EOF closes the write side toward the physical Docker client.

The guest Docker proxy keeps this distinction. Ordinary streamed requests retain client cancellation because the physical endpoint absorbs valid client half-closes. Upgraded tunnels preserve half-close behavior and close both directions after a full client disconnect. Real-VM gates cover `logs --follow`, events, attach, BuildKit, and connection cleanup.

## Published-port reconciliation

The proxy sends `Ports.Reconcile` with the complete set of container IDs on startup and after each Docker event-stream reconnect. The daemon atomically releases committed admissions for absent containers and leaves pending `ContainerCreate` admissions unchanged.

## Hermetic registry mirrors

- HTTPS registry mirror URLs remain valid.
- HTTP mirrors are valid only with a non-loopback IP literal and an explicit nonzero port. Hostnames, loopback addresses, unspecified addresses, and user information are rejected.
- The daemon passes registry mirrors in a base64url-encoded JSON kernel argument. The guest dockerd wrapper adds one `--registry-mirror` flag per URL and an `--insecure-registry` flag for each HTTP mirror.
- Mirror URLs are configuration, not secrets. Stage 2 still requires a matching IP or CIDR in `egress.allow` and refuses DNS.

## Hosted gates

- `mise run test:vm` runs the boot, network recovery, published-port, production Docker endpoint and proxy, and installed-unit recovery gates serially.
- Hosted Linux Check repeats the real Unix-socket disconnect classifier under the race detector.
- Hosted VM and end-to-end jobs start a systemd user manager before testing daemon unit behavior.
