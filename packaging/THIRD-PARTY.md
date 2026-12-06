# Third-party software and corresponding sources

Release source sets contain all Ubuntu source packages, including inherited base
packages and every `Built-Using` dependency, not only copyleft packages.
`packages/arm64.tsv` and `packages/amd64.tsv` identify the installed versions.
`packages/{arm64,amd64}.manifest.json` preserves the image build identities.
`ubuntu/` contains the exact source descriptors and archives. Sources still indexed
are verified against the signed Ubuntu Sources indexes used by the binary installation.
P5-T3-B3 permits exact older Built-Using versions from Launchpad's Ubuntu primary archive over HTTPS.
Installed packages' primary sources must remain in the live indexes, even if also
listed in Built-Using. A missing primary source fails without contacting Launchpad.
Under P5-T3-B4, fallback pairs must be approved in `images/launchpad-sources.tsv`.
The collector verifies the `.dsc` against its committed SHA-256 pin before trusting
its source/version and source-file checksums. Unlisted pairs and descriptor mismatches
fail closed. The downloaded `.dsc` is retained and checksummed.
`packages/{arm64,amd64}.sources.tsv` records origin `ubuntu` or `launchpad` for each
source/version. A failure to verify a live-index source does not trigger a fallback.
Package copyright and license files remain under `/usr/share/doc` in the guest.

## Docker source and notice review

Reviewed on 2026-12-06 against the installed arm64 debs from
<https://download.docker.com/linux/ubuntu/>, using dpkg file lists, Debian changelogs
and executable version output. P5-T3-B1 approves upstream tags or commits as the
vendor source. `images/vendor-sources.tsv` binds each approved binary package version
to its upstream revision, archive URL, downloaded SHA-256 and notice file.

- Docker Engine `29.10.1`: `dockerd --version` reports `54cd494`.
  The Moby commit archive resolves that prefix to
  `54cd494d0b39abfc7a958fcc876f706271f8b909`. The `v29.10.1` Moby tag does not resolve,
  so the ledger uses the exact commit instead. This source also contains `docker-proxy`.
- Docker CLI `29.10.1`: tag `v29.10.1` resolves to
  `c48360f51c53d2029ab6721ad4d012f9e14df846`, matching binary prefix `c48360f`.
- containerd `2.4.2`: tag `v2.4.2` resolves to
  `b7a25261e029d68978bbf290df0a62fc819b3c51`, matching `containerd --version`.
  The same source contains `ctr` and `containerd-shim-runc-v2`.
- Bundled runc `1.5.3`: tag `v1.5.3` resolves to
  `46365c62967c76a765a5e347f48f0c7b3b571fe9`, matching `v1.5.3-0-g46365c62`.
  runc links dynamically to Ubuntu's `libseccomp2`; its source is collected with Ubuntu.
- Buildx `0.39.1`: tag `v0.39.1` resolves to
  `334b63fe2bb0f0e89a8fd067704a0d113f57ec25`, matching `docker-buildx version`.

All five vendor mappings match embedded commit identifiers. None relies only on an inferred
version-to-tag mapping. Tag resolution can be checked with GitHub's
`/repos/OWNER/REPO/commits/TAG` API, using the repositories in the ledger.
The package changelogs separately identify Engine/CLI `v29.10.1`, containerd `v2.4.2`
and Buildx `v0.39.1`.

RootlessKit, `docker-ce-rootless-extras` and Compose are not installed.
The Ubuntu AppArmor `rootlesskit` profile is not a RootlessKit executable.
No source row is needed for an absent vendor package.

Docker's bundled static `docker-init` is removed. Under P5-T3-B2, the guest installs
Ubuntu's `tini-static` package only. It replaces `/usr/libexec/docker/docker-init`
with a symlink to `/usr/bin/tini-static`. Docker's existing init lookup therefore uses the Ubuntu
binary, including for `docker run --init`. Ubuntu splits the static executable into
`tini-static`, from the `tini` source. The dynamic `tini` binary package is not installed.
The package manifest records Tini and its `Built-Using` glibc source identity.
The Ubuntu collector requires both exact sources and rejects a release if either is unavailable.
Tini's MIT notice and the applicable glibc notices remain in Ubuntu's package
copyright files and corresponding source packages. There is no vendor Tini source row.

The five Go projects above use Apache-2.0 for their own code.
Bundled dependencies retain their individual licenses. Full upstream license,
copyright and NOTICE files, including those in the source archives' dependency
trees, are reproduced in `images/vendor-notices/*.txt`. These files and the ledger
are installed under `/usr/share/doc/sbxr-vendor/` in the guest and copied alongside
the archives in `docker/`. Original license files also remain in the source archives.
The collector rejects unreviewed versions, missing required components or notices,
and archive digest mismatches. It does not substitute newer sources.

## Linux

Linux is licensed under GPL-2.0-only, with Linux-syscall-note for the userspace API.
`kernel/linux.tar.xz` is verified against `build/scripts/guest-kernel/source-pin.sh`.
`kernel/{arm64,amd64}/` contains each candidate's resolved config, release string and notice.
`build/` contains the checkout's defconfigs, fragments, pins, build/stage scripts,
validator sources and instructions. See `build/scripts/guest-kernel/README.md`.
The source merger rejects an image whose kernel differs from its native candidate.

## libkrun

libkrun is licensed under Apache-2.0. Preserve the producer's
`libkrun-LICENSE.txt` alongside the host library when packaging host assets.
See <https://github.com/containers/libkrun/blob/main/LICENSE>.
This guest source set does not replace that host-side license notice.

## Integrity and distribution

Verify every file with `sha256sum -c SHA256SUMS` from the source-set directory.
The release packager must ship this complete directory unchanged and copy notices
alongside the host and guest assets. No registry upload is performed by collection
or merge.
