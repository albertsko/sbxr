# 0010: Keep Ubuntu snapshots authoritative and fall back for package downloads

## Problem

The [arm64 libkrun build](https://github.com/albertsko/sbxr/actions/runs/46413814340) exhausted eight retries downloading packages from `snapshot.ubuntu.com`. A live archive may still have those files, but resolving against its current package indexes could select different dependencies.

## Decision

Keep the snapshot timestamps and base images in [`mise.toml`](../../mise.toml). Do not add a package lock. Separate package selection from byte delivery:

- Apt selects packages from the pinned snapshot. A loopback HTTP relay serves snapshot metadata from that snapshot only. CI caches the raw metadata by timestamp, suite and architecture. Restoring the cache does not authorize its contents: apt must verify the Ubuntu archive signature and index hashes as on a cold build.
- For `.deb` pool paths, the relay tries the snapshot, then the same pool path at Ubuntu's architecture-specific archive, then the filename in Launchpad's primary archive. Apt checks the downloaded bytes against the authenticated index. A mirror does not get to supply a different version or digest.
- Keep the separate Docker package pins and hashes unchanged. For the Darwin sysroot, fetch Debian pool paths with fallback mirrors and check the existing SHA-256 pins before extraction.

This satisfies the [pinning and guest image requirements](../../PROMPT.md) even when two builds fetch a package from different servers. A cold build still needs the signed snapshot metadata. If no source serves the authenticated package, the build must fail rather than use a replacement.
