# Third-party software and corresponding sources

Release source sets contain all Ubuntu source packages, including inherited base
packages and every `Built-Using` dependency, not only copyleft packages.
`packages/arm64.tsv` and `packages/amd64.tsv` identify the installed versions.
`packages/{arm64,amd64}.manifest.json` preserves the image build identities.
`ubuntu/` contains the exact source descriptors and archives verified against the
signed Ubuntu Sources indexes used by the binary installation.
Package copyright and license files remain under `/usr/share/doc` in the guest.

## Docker release gate

**BLOCKED: Docker corresponding-source review is not complete.**

`images/vendor-sources.tsv` intentionally has no approved rows.
An upstream tag alone does not establish correspondence to Docker's binary debs.
The review must bind each installed package version to all bundled components,
their licenses, exact revisions, verified source archives and shipped notices.
This includes containerd.io's runc, vendor patches and packaging/build inputs.
No release source set is eligible for publication until this review is complete.
Do not replace an unavailable exact source with a newer version.

The binary repository is <https://download.docker.com/linux/ubuntu/>.
Vendor packaging moved from <https://github.com/docker/docker-ce-packaging>
to <https://github.com/docker/packaging/tree/main/pkg/docker-engine>.
These locations are review starting points, not proof of correspondence.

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
