# sbxr

Run a Linux OCI image as a persistent local microVM. Install the image once, then boot offline from the VM's own disk. You don't need a host container engine.

## Quickstart

Use Apple silicon (macOS 14+) or Linux (amd64 or arm64, KVM, glibc 2.35+). See [installation requirements](docs/usage.md).

```sh
brew install albertsko/tap/sbxr
sbxr doctor
sbxr add dev
sbxr start dev
sbxr exec dev -- cat /etc/os-release
sbxr sh dev
```

The default VM runs Ubuntu with Docker. Exit the shell, then run `sbxr stop dev` on the host. Stopping preserves your files.

## Guides

- [Usage](docs/usage.md)
- [Configuration](docs/configuration.md)
- [Development](docs/development.md)
- [Releases](docs/releases.md)
