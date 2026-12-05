# Building libkrun

The supported Linux minimum is glibc 2.43 (Ubuntu 26.04 LTS).
Older hosts are unsupported and may fail to load the bundled libkrun.

Run `mise run libkrun:build` on a native Linux or Apple Silicon macOS host.
Linux builds run inside `ubuntu:26.04` using Docker, mise-managed Rust, and locked, offline Cargo.
Each Linux CI job builds its own architecture, checks the packaged ELF and checksum, then runs the CLI version
and library context create/free checks in `ubuntu:26.04` before uploading the archive.
The context check also rejects implicit firmware loading. macOS keeps the signed bundle build.

To build Linux arm64 using the Lima VM, copy the checkout to a writable directory inside `sbxr-linux`.
Run this command there:

```bash
scripts/libkrun/linux.sh scripts/libkrun/build.sh
```

Artifacts are written to `dist/libkrun/<target>/`. Building a candidate does not change the published checksum pins.
Lima's default read-only macOS mounts cannot receive build output.
