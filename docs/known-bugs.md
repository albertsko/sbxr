# Known bugs

Current v0.2.0 limitations:

- **Docker streams need a vsock half-close workaround.** The configured libkrun version resets both
  directions when input closes. sbxr uses [Docker stream framing](../internal/proto/dockerstream/stream.go)
  to preserve the response after input EOF. The current pin is in [mise.toml](../mise.toml).
  Revisit stock libkrun 2.0 after release before removing the workaround.
- **Linux arm64 has build/load coverage only.** Supported runtime coverage is macOS Apple Silicon and
  Linux amd64 with KVM. A successful arm64 build does not prove a guest boots.
- **Archives require the same architecture and boot ABI.** Export requires a stopped VM. There is no
  cross-architecture conversion, live migration, or snapshot support. See [VM archives](archives.md).

See [Lifecycle operation](lifecycle.md#manual-evidence-still-required) for the scope of service and upgrade evidence.
