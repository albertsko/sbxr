# Building libkrun

The supported Linux minimum is glibc 2.39 (Ubuntu 24.04 LTS).
Older hosts are unsupported and may fail to load the bundled libkrun.

Run `mise run libkrun:build` on a native Linux or Apple Silicon macOS host.
Linux builds run inside `ubuntu:26.04` using Docker, mise-managed Rust, and locked, offline Cargo.
This build image is intentionally unpinned. The guest Ubuntu base is separately digest-pinned in
[`images/packages.env`](../../images/packages.env). Neither promises byte-repeatable builds.
macOS requires 14.0 or newer. Runtime support is Apple Silicon macOS and Linux amd64 KVM.
Each Linux CI job builds its own architecture, checks the packaged ELF and checksum, then runs the CLI version
and library context create/free checks in `ubuntu:24.04` before uploading the archive.
The context check also rejects implicit firmware loading. macOS keeps the signed bundle build.

To build Linux arm64 using the Lima VM, copy the checkout to a writable directory inside `sbxr-linux`.
Run this command there:

```bash
scripts/libkrun/linux.sh scripts/libkrun/build.sh
```

Artifacts are written to `dist/libkrun/<target>/`. Update source and patch inputs in one PR and run native checks.
The release train consumes the native outputs directly, without separate library tags or published checksum pins.
Lima's default read-only macOS mounts cannot receive build output.
