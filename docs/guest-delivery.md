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

## First use and upgrades

Release binaries carry both `main.guestVersion` and `main.guestDigest` linker
strings. A partial or malformed identity fails closed. Daemon startup and
`sbxr doctor` select offline without downloading. Each new worker resolves the
current selection and verifies its kernel and root before spawning. Existing
workers keep their original files.

Run `sbxr guest upgrade` to verify and select the newest release from `compat-1`.
The command never stops workers. Future boots across all configured hosts share
the selection. Restart a host explicitly when ready to use the upgrade.
`sbxr doctor` reports the built-in and selected identities, architecture and
verified cache availability without contacting the registry.

The per-user cache stores raw files in `Cache/guest/blobs/<raw-sha256-hex>` and
metadata in `Cache/guest/index/<index-hex>`. Selection survives cache cleanup in
`State/guest-selection.json`. `Cache` and `State` are the directories reported by
the local paths resolver. Missing or damaged files require connectivity on the
next boot, without clearing selection or downgrading. Restore a verified cache
backup for offline recovery. Never change or remove host data disks to repair
the guest cache.

For disposable verification users, import a local OCI layout without networking:

```sh
sbxr-guest-artifact seed --layout new-layout --digest sha256:<guest-index-hex>
```

`seed` uses the same metadata and payload verifiers as downloads. It does not
change selection or override the binary's compiled identity.

Only development binaries with both linker strings empty use installed local
guest files or `SBXR_IMAGE_DIR`. That override changes only the kernel, root and
manifest. Libkrun and initramfs remain installation-owned. `mise run build`
builds this development mode. The release-shaped VM verification test compiles
a separate binary with nonempty identity and a test-only loopback registry
client. Production binaries contain no registry override.

See [`guest_commands.go`](../cmd/sbxr/guest_commands.go),
[`host.go`](../internal/local/daemon/host.go) and
[`seed.go`](../internal/guestdist/seed.go).

## Maintainer setup

GHCR packages are private by default. In the GitHub package settings for
`sbxr-guest`, set package visibility to **Public** before distributing a release.
Verify anonymous pulls of the published digest. Repository visibility alone
does not make the package public. Sources use the same package with a separate immutable manifest.
Do not solve a private package by adding end-user credentials. Resume only failed publication jobs with
the original candidate after changing visibility. See the [release checklist](../CONTRIBUTING.md#releases).

## Sources and package alerts

The GitHub release's `guest-checksums.txt` binds the guest index and source manifest digests.
Use the source digest, not a moving tag, to retrieve the source OCI image from
`ghcr.io/albertsko/sbxr-guest@sha256:<source-hex>`. Its compressed source layer contains the merged
Ubuntu, Docker and kernel sources, build inputs, `SHA256SUMS`, and `THIRD-PARTY.md`.
Retain old source manifests while matching binaries remain available. Never remove historical source assets.

To read one verified package inventory without downloading the source archive or guest disk:

```sh
go run ./cmd/sbxr-guest-artifact packages \
  --ref ghcr.io/albertsko/sbxr-guest@sha256:<source-hex> \
  --guest-digest sha256:<guest-index-hex> --arch arm64
```

The daily/manual [update workflow](../.github/workflows/update.yml) compares both published inventories
with fresh signed Ubuntu `resolute-security` and Docker stable indexes. Ubuntu updates-only versions do
not trigger alerts. Every newer Docker version triggers review because Docker has no security-only pocket.
One issue per published guest digest lists affected binary versions and architectures. Identical runs do not
rewrite the issue. Failed authentication, metadata or network reads fail the job, not report a clean result.
Only known pre-OCI releases `v0.1.0` through `v0.1.3` may skip missing guest checksums.

Review the issue, update Docker pins and corresponding sources/notices when needed, and cut a patch `v*`
release through the normal exact-candidate gates. Ubuntu fixes enter the fresh signed release solve.
The alert does not build, upgrade users, or publish a release.
