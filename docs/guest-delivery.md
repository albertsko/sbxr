# Guest delivery contract

The publisher stages guest content as an OCI image index in
`ghcr.io/albertsko/sbxr-guest`. `compat-1` is the upgrade tag.
Installed clients read anonymously over TLS from this compiled repository only.
Only the publisher consults registry credentials.

## Stage and publish

Build `./cmd/sbxr-guest-artifact` separately. This publisher-only command is not
part of the installed archives.

```sh
sbxr-guest-artifact pack --version v1.2.3 --images images --out new-layout
sbxr-guest-artifact push --layout new-layout --ref ghcr.io/albertsko/sbxr-guest:compat-1
```

Run publication only in the release environment, not during local development.
Tests publish exclusively to an ephemeral loopback registry.
`pack` requires a nonexistent destination and both `linux-amd64` and
`linux-arm64` input directories. Each contains `kernel`, `root.ext4`,
`THIRD-PARTY.md` and `SHA256SUMS`, as produced by `tasks/image/build`.
Packing verifies the raw checksums, streams the root, and emits deterministic
blobs. On failure, remove the incomplete destination before retrying.
Standard output contains only the guest index digest. It is not the digest of
the OCI layout's wrapping `index.json`. `push` copies without conversion and
checks the remote tag's digest against the staged index.

## Schema and validation

The guest index uses `application/vnd.oci.image.index.v1+json` and has exactly
two children: `linux/amd64` and `linux/arm64`. The host OS never changes that
selection, including on macOS. Children use normal OCI image manifests and
configs, not filesystem tar archives.

The index, child descriptors and child manifests carry:

- `org.opencontainers.image.version`: a full semver with the `v` prefix.
- `io.sbxr.compatibility`: the canonical integer string `1`.

Each child has exactly two ordered file layers:

1. `application/vnd.sbxr.kernel.v1`: identity-encoded external kernel.
2. `application/vnd.sbxr.root.ext4.v1+gzip`: gzip of the raw ext4 image.

Each layer descriptor carries `io.sbxr.raw.sha256` (canonical `sha256:` digest)
and `io.sbxr.raw.size` (positive decimal byte count). The descriptor's normal
digest and size describe the encoded blob. Kernel raw and encoded identities
must match. Raw limits are 256 MiB for kernels and 8 GiB for roots.
Metadata is limited to 1 MiB. Config `rootfs.diff_ids` records raw digests.
Config label `io.sbxr.notices` contains the guest notices, so boot does not
require an extra notices download.

Resolution pins the index and selected child by digest before reading config
or layer blobs. Metadata hashes, sizes, media types, version, compatibility
and platform must agree. External descriptor URLs and inline descriptor data
are rejected. Annotations never supply a repository, command or output path.
Retagging cannot change an already resolved `Ref`.

## Boundaries

Guest compatibility describes the boot contract: an external architecture-native
kernel and a read-only ext4 root with the expected guest userspace. The host
archive owns libkrun, helpers and `libexec/sbxr/initramfs.cpio`, including the
`sbxr-guest` init program. Guest upgrades do not replace those host files.
The agent protocol is a separate version, not guest compatibility.

Package inventories and corresponding release sources are release-compliance
outputs, not boot-cache layers. Their publication is separate from this index.
The cache, upgrade selection and CLI boot integration are separate consumers of
this contract. The implementation is in
[`internal/guestdist/artifact.go`](../internal/guestdist/artifact.go).

## Maintainer setup

GHCR packages are private by default. In the GitHub package settings for
`sbxr-guest`, set package visibility to **Public** before distributing a release.
Verify anonymous pulls of the published digest. Repository visibility alone
does not make the package public. Do the same for separately published source
packages. Do not solve a private package by adding end-user credentials.
