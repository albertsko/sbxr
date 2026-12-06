# Guest images

This directory builds the three files a host VM boots, for `linux/arm64` and `linux/amd64`:

- `kernel`: the external kernel loaded by `krun_set_kernel`, built from a pinned kernel.org release.
- `initramfs.cpio`: the host-built static Go PID 1 that mounts the disks and starts systemd.
- `root.ext4`: the read-only root image.

## Build

```sh
mise run image:build                 # native architecture
mise run image:build --arch arm64    # on arm64 only
mise run image:build --print-dir     # print the path, with no build or filesystem changes
mise run image:build --arch arm64 --kernel-dir /absolute/candidate --out /absolute/new-output --release
```

The task needs `docker` with `buildx` and a native Linux builder. It uses the `sbxr-image-gc1`
docker-container builder with `BUILDKIT_IMAGE`. Set `BUILDX_BUILDER` to select an existing builder.
Foreign architectures are rejected. Linux amd64 builds run in Actions.

Development outputs go to `$XDG_CACHE_HOME/sbxr/deps/image/dev/linux-<arch>/` (default `~/.cache`).
Test overlays use a separate `test-<digest>` directory. Builds always run the Docker solve and rebuild
the host initramfs. They never return a previous root without a solve. CI image handoff keys are
workflow-run-specific, so a previous run cannot skip image preparation.
Release mode requires a native candidate, rejects even empty overlay environment variables and reused
output paths, and runs one `docker buildx build --pull --no-cache` with one final `image` target.

Each output directory holds:

| File                | Content                                                                                               |
| ------------------- | ----------------------------------------------------------------------------------------------------- |
| `kernel`            | arm64: raw `Image` (`KRUN_KERNEL_FORMAT_RAW`, 0). amd64: ELF `vmlinux` (`KRUN_KERNEL_FORMAT_ELF`, 1). |
| `initramfs.cpio`    | Uncompressed `newc` archive.                                                                          |
| `root.ext4`         | Read-only ext4 root image without a journal, label `sbxr-root`.                                       |
| `packages.tsv`      | Binary/source identities, Built-Using, architecture and origin of every installed package.            |
| `kernel-NOTICE.txt` | Kernel license and historical corresponding-source attribution.                                       |
| `manifest.json`     | Architecture, kernel release, payload/config/source hashes and guest Ubuntu base.                     |
| `SHA256SUMS`        | Hashes of the files above.                                                                            |

## Corresponding sources

Release builds also export `sources/{ubuntu,docker}/`, source checksums,
a receipt binding sources to `packages.tsv`, `sources/origins.tsv`, and `THIRD-PARTY.md`.
Development builds do not collect sources and are not release candidates.
Collection mounts the installed solve's signed apt indexes and configuration before
the shipping root removes the indexes. It never refreshes those indexes.
Every exact Ubuntu source version and `Built-Using` pair is downloaded in an empty
directory. Versions present in the installed solve's Sources indexes are checked
against their signed sizes and SHA-256 digests.
A Built-Using version absent from those indexes uses Launchpad's Ubuntu primary
archive at its exact `+sourcefiles/<source>/<version>/` URL. The collector checks the
descriptor's source/version and every listed file's size and SHA-256 against the `.dsc`.
The descriptor comes over HTTPS; the stable-file endpoint provides no independent
descriptor checksum. By maintainer decision, the `.dsc` is trusted over HTTPS without a pin.
The downloaded descriptor is retained and included in `SHA256SUMS`.
`origins.tsv` records each exact source/version with origin `ubuntu` or `launchpad`.
Bad live metadata or failed live downloads do not trigger this fallback.
An installed package's primary source must exist in the live indexes, even when
the same source/version also appears in Built-Using. Missing primary sources fail before contacting Launchpad.
If the exact source is unavailable from both locations, collection fails, never substitutes a newer version.

[`vendor-sources.tsv`](vendor-sources.tsv) records the reviewed Docker sources.
Reviewed upstream tags or commits are accepted. The approved rows cover Engine, CLI,
containerd, bundled runc and Buildx.
All five vendor source revisions match embedded binary commit identifiers.
Moby uses a commit archive because its `v29.10.1` tag does not resolve.
The other four archives use tags checked against their embedded commits.
Docker's static `docker-init` is removed and replaced with a symlink to Ubuntu's
`/usr/bin/tini-static`. Only Ubuntu's `tini-static` binary package is installed. It records glibc in `Built-Using`,
so the collector requires both exact Ubuntu sources. The VM acceptance test exercises `docker run --init`.
Before approving each release, demonstrate relinking tini against the supplied libc source and retain the
commands and result with the release evidence. Source collection alone does not demonstrate relinking.
RootlessKit, rootless extras and Compose are absent.
See [`THIRD-PARTY.md`](../packaging/THIRD-PARTY.md) for the review evidence and licenses.
The full imported upstream and dependency notices in `vendor-notices/` ship in
`/usr/share/doc/sbxr-vendor/` and alongside the vendor source archives.
The collector rejects unreviewed package versions, missing components or notices,
and archive digest mismatches.

Merge the two native Actions outputs offline:

```sh
mise run image:sources IMAGE_OUT KERNEL_OUT NEW_DIR
cd NEW_DIR
sha256sum -c SHA256SUMS
du -sh .
```

Both inputs contain `linux-arm64` and `linux-amd64` children.
The merger checks each image's kernel against its candidate, binds resolved config
and release metadata to the image manifest, and verifies both upstream tarballs
against the checked-out kernel source pin. It deduplicates identical source filenames only
when their digests match. It rejects divergent files, missing inputs and reused outputs.
The image checksum inventory must cover the source metadata and origin receipt, plus every entry
in the inner source inventory. Independently added source directories are rejected.
The output parent must exist outside every recursively copied input, including through
symlink aliases, so staging cannot copy itself.
It writes `packages/{arm64,amd64}.tsv`, per-architecture `*.sources.tsv` origin receipts,
`ubuntu/`, `docker/`, `kernel/`,
build inputs, notices and `SHA256SUMS`, then renames the temporary directory atomically.
The merger performs no network lookup. The release train packages that directory unchanged.
Local Mac tests use native arm64 and a two-architecture fixture, not an amd64 build.

## Pins

[`packages.env`](packages.env) holds the guest Ubuntu base digest and exact Docker package versions, including epochs.
[`source-pin.sh`](../scripts/guest-kernel/source-pin.sh) selects the native kernel source.
`mise.toml` pins BuildKit and the Dockerfile frontend, not historical kernel/library archives.
Image builds do not normalize timestamps, UUIDs or directory hash seeds.

[`docker.asc`](docker.asc) is Docker's [published release key](https://download.docker.com/linux/ubuntu/gpg),
reviewed on 2026-12-06 using `gpg --show-keys --with-fingerprint`:
`9DC858229FC7DD38854AE2D88D81803C0EBFCD88` (Docker Release, CE deb).
The signing subkey is `D3306A018370199E527AE7997EA0A9C3F273FCD8`.
The key is scoped to Docker's source with `Signed-By`, following
[Docker's apt installation instructions](https://docs.docker.com/engine/install/ubuntu/#install-using-the-apt-repository).
No Docker key is added to Ubuntu's trusted keyring.

Ubuntu packages, including image-building tools, come from live signed archives.
`packages.tsv` records installed versions. Byte reproducibility is not a release contract.

The manifest has this tab-separated header:

```text
binary	version	arch	source	source_version	built_using	origin
```

[`package-manifest.sh`](package-manifest.sh) queries the final guest dpkg database, not the tools stage.
Rows are sorted by binary identity. Debian epochs, binary/source version differences and `all` architectures
are preserved. Continuation whitespace becomes spaces, and an absent Built-Using field stays empty.
Only installed packages are included, including installed packages marked held.
The four Docker packages selected in `packages.env` receive origin `docker`, with exact approved versions required.
Other packages receive origin `ubuntu`.
Run the portable golden fixture with `bash scripts/ci/image-build-test.sh`.
Add `--linux` to also query a disposable real Linux dpkg database through the current Docker context.

### Package removal results

Arm64 Mac/Lima validation on 2026-12-06:

- Compose: omitted. Docker startup and the complete `mise run test:e2e` Docker workflows passed without it.
- `kmod`: omitted. `mise run test:vm` passed Docker startup, networking/firewall, AppArmor and persistence.
  The kernel acceptance probe also confirmed that `modprobe` is absent.
- Extra QEMU emulators: removed after package installation, keeping the opposite-architecture executable
  and registration. The kernel acceptance probe confirmed one remaining emulator and passed both a foreign
  container and a network-disabled, uncached Buildx scratch build that executed the foreign binary.
- `nftables`: retained as a hard dependency of `docker-ce`.
  An independent `apt-get -s remove nftables` trial also selected `docker-ce` for removal.
  The retained package passed the kernel firewall and end-to-end network-policy workloads.

The foreign Buildx and dependency-removal probes were temporary acceptance additions to
[`e2e/testdata/kernel/accept.sh`](../e2e/testdata/kernel/accept.sh).
Native amd64 image/KVM verification remains an Actions gate, not a local result.

## Root image

`images/Dockerfile` stage `rootfs`:

- Starts from `UBUNTU_IMAGE` and uses its live `ubuntu.sources` and Ubuntu archive keyring. Apt fetches signed `resolute`, updates and security indexes immediately before installation in both `tools` and `rootfs`. Both architectures retain the pinned base's Ubuntu archive and security servers without URI rewrites. `APT::Update::Error-Mode=any` makes any failed source fail the build.
- Enables matching Ubuntu `deb-src` entries without changing the base's URIs or suites.
  Upgrades Ubuntu packages with `apt-get upgrade --with-new-pkgs` under apt's normal phasing.
  The build fails on held packages or any pending Ubuntu upgrade.
  Index failures, expired/bad signatures and unresolved exact versions fail the build.
- Installs exact versions of `docker-ce`, `docker-ce-cli`, `containerd.io` and `docker-buildx-plugin`
  from Docker's live signed resolute archive using `pkg=version` pins per
  [Docker's Ubuntu guide](https://docs.docker.com/engine/install/ubuntu/).
  The manifest checks installed Docker versions, including epochs.
- Adds `systemd`, `systemd-sysv`, `iptables`, `ca-certificates`, and `qemu-user` with `qemu-user-binfmt`.
  It also adds `e2fsprogs` (the initramfs checks and formats the data disk with it), `udev`, `dbus`,
  `apparmor` (Docker loads its `docker-default` profile), and `procps` (`docker top` runs `ps`).
  Packages are installed without recommends. The QEMU emulators are static and registered with the `F` flag,
  so foreign-architecture containers work in any mount namespace.
  The build fails if an emulator is dynamic or a registration lacks `F`.
  Only the opposite-architecture emulator and its binfmt registration remain.
- In the same step, removes apt lists and caches, apt and dpkg logs, `/usr/sbin/policy-rc.d`, the official image's `/etc/apt/apt.conf.d/docker-*`, `/var/lib/dbus/machine-id`, and leaves `/etc/machine-id` empty.
- Sets `multi-user.target` as the default and creates `/sbxr/data`, `/dev`, `/proc`, `/sys`, `/run`, and the two `/var/lib/{docker,containerd}` bind targets.
- Exports empty regular `/etc/hostname` and `/etc/resolv.conf` bind targets using COPY layers, outside BuildKit's special mounts.
- Moves `/root` to `/var/roothome` and `/home` to `/var/home` and leaves symlinks, as Fedora CoreOS does, so home directories are writable and persistent. `/etc/tmpfiles.d/home.conf` replaces systemd's `Q /home` entry, which fails on the symlink.

The `root-ext4-build` stage mounts the final Linux root read-only and imports that directory directly
with `mke2fs -t ext4 -O ^has_journal -L sbxr-root -d`. Allocated blocks and entry counts determine
data and inode headroom. `e2fsck -fn` must succeed. Tools stay outside the imported tree.
No root tar, OCI export or intermediate tree copy is involved. Package-created journal directory ACLs remain intact.

On native Linux with rootful Docker, run `bash scripts/ci/image-metadata-test.sh arm64` (or `amd64`).
The test seeds a capability, named access ACL and directory default ACL in a test-only tree through
the same Dockerfile import. It mounts the finished image with `mount -o loop,ro,noload` inside a
privileged disposable container and checks exact metadata, label, journal absence and read-only state.
Rootless Docker cannot perform the required loop mount. The test fails rather than skipping it.

## Kernel

The [native kernel producer](../scripts/guest-kernel/README.md) supplies `kernel`, `kernel.release`,
`kernel.config` and `linux.tar.xz`. The image builder checks format, config and the pinned source digest.
Without `--kernel-dir`, development builds obtain and reuse a candidate keyed by producer inputs.
On macOS this producer runs in Lima `sbxr-linux`, with the configured Go version and distro LLVM.
The candidate kernel and host-built cpio are exported alongside the root, never inside it.
The external initramfs contains no modules.
Boot, networking, confinement and Docker features are built in.

The root image contains no loadable modules, module metadata or indexes, `System.map*`, or `/boot/config-*`.
The `kmod` package is omitted because these features are built in.
Read `/proc/config.gz` to inspect the running kernel. `packages.tsv` describes installed packages only.
The image output keeps `kernel-NOTICE.txt` and does not export a `kernel.modules.builtin` sidecar.

`manifest.json` records `arch`, `kernel_release`, `kernel_source_sha256`, `kernel_payload_sha256`,
`kernel_config_sha256` and `ubuntu_image`. `SHA256SUMS` covers the raw root, kernel and all sidecars.
Digests are lowercase SHA-256 hex with no prefix. Source collection and release packaging add the
corresponding-source set separately.

The VMM selects the kernel loader from the host architecture: raw (0) for arm64, ELF (1) for amd64.
Worker configuration and newly written manifests contain no loader format.
Older kernel archives may retain the `format` key. The archive validator ignores it and still checks the kernel bytes.

## Boot contract

The VMM boots `kernel` with `initramfs.cpio` and attaches two virtio-blk disks. The initramfs finds each disk by its virtio-blk serial, which is the `block_id` given to `krun_add_disk`, so device order does not matter. A serial has at most 20 bytes.

| Disk | `block_id` (default) | Access     | Content                                    |
| ---- | -------------------- | ---------- | ------------------------------------------ |
| root | `sbxr-root`          | read-only  | `root.ext4`                                |
| data | `sbxr-data`          | read-write | Sparse raw file, ext4 after the first boot |

Kernel command line:

```text
console=hvc0 rdinit=/init panic=-1 [reboot=k] [sbxr.root=<serial>] [sbxr.data=<serial>] [sbxr.data_init=blank]
```

- `console=hvc0`: the virtio console carries the boot log.
- `panic=-1`: a kernel panic reboots at once, which ends the libkrun VM.
- `reboot=k`: AMD64 only. It forces reboot through libkrun's emulated i8042 reset device.
- `sbxr.root`, `sbxr.data`: override the default serials.
- `sbxr.data_init=blank`: allows formatting the data disk. The host passes it only when the creation marker matches the current data disk file. The host clears the marker at first readiness. The initramfs formats the disk only when this parameter is set, the disk has no ext2/3/4 superblock magic, and its first and last MiB are all zero bytes. These checks do not inspect all disk contents.

Boot steps in [`internal/guest/boot`](../internal/guest/boot):

1. Mount `/proc`, `/sys`, and `devtmpfs`. The guest kernel needs no initramfs modules.
2. Mount the root disk read-only at `/sysroot`.
3. If the data disk is ext4, run `e2fsck -p` from the root image. Exit code 4 or higher stops the boot. If it is not ext4, format it only under the rule above, otherwise stop the boot.
4. Mount the data disk at `/sbxr/data` and check `layout` (current version `1`; a different version stops the boot).
5. Mount overlays on `/etc` and `/var`, with the root image as the lower layer and `upper` and `work` directories on the data disk. The options are `index=off,metacopy=off,xino=off,redirect_dir=nofollow`, so an upper layer stays valid when an upgrade replaces the root image.
6. Bind `/sbxr/data/docker` to `/var/lib/docker` and `/sbxr/data/containerd` to `/var/lib/containerd`, so both stores are on ext4 and not on the overlay.
7. Mount executable tmpfs on `/run`, copy `/init` to `/run/sbxr/sbxr-guest`, install the embedded runtime units and network configuration, and bind the runtime hostname and resolver files.
8. Move `/dev`, `/proc`, and `/sys` into the new root, unlink the old `/init`, move the root mount, chroot, and exec `/sbin/init` (systemd).

On any error the initramfs prints `guest init: <reason>` on the console and stops the VM. AMD64 reboots through i8042 because libkrun does not expose an ACPI power-off device. Other architectures power off.

The AMD64 compatibility exception is `/usr/lib/systemd/system-shutdown/sbxr-poweroff-reset`,
installed only on amd64 by `tasks/image/build`. The hook converts systemd's final power-off
into an i8042 reboot so the host VMM process exits. Arm64 uses native power-off.
No `/run/initramfs/shutdown` exitrd is installed alongside the hook.

The exitrd replacement remains unproven until Linux amd64 KVM testing establishes that PID 1
entered `/shutdown`, the worker exited normally without a second boot, and the disposable data
disk was clean before another boot could repair it. A hardlink and successful worker exit alone
are not sufficient. If the exitrd cannot leave the data disk unmounted or cleanly read-only,
retain this hook rather than ship both mechanisms.

`TestGuestPoweroffExitsVM` checks the hook's presence on amd64 and absence on arm64,
rejects an installed exitrd, issues guest `poweroff`, and requires normal worker exit within
30 seconds. The `VM` workflow's `linux-amd64 KVM (./internal/host/vmtest)` job runs this test
and the persistent-data tests. Its `vm-linux-amd64-<job-index>-<sha>` artifact retains
`test.log` and `guest-poweroff-serial.log` on success and failure.
The `E2E` workflow's `linux-amd64 KVM (<shard>)` jobs supply the full end-to-end gates.
These jobs currently verify the retained hook, not the proposed exitrd or pre-repair disk cleanliness.

Data disk layout (version 1):

```text
/sbxr/data/layout          "1"
/sbxr/data/etc/{upper,work}
/sbxr/data/var/{upper,work}
/sbxr/data/docker          bound to /var/lib/docker
/sbxr/data/containerd      bound to /var/lib/containerd
```

systemd generates `/etc/machine-id` on the first boot and keeps it in the `/etc` upper layer, so each data disk gets its own ID and keeps it across root image upgrades.

## Host boot archive

`guest:build` cross-compiles both static guest executables and packages each with the host build tool:

```sh
mise run guest:build --arch all --out bin/guest
# bin/guest/linux-{arm64,amd64}/initramfs.cpio
sbxr-build initramfs --init /path/to/static/guest-ELF --out /path/to/initramfs.cpio
```

Each uncompressed newc archive contains exactly one regular `init`, mode `0100755`, uid/gid 0 and mtime 0, followed by the terminator. No Docker, applet execution, or runtime packaging is involved. Installation keeps the archive at `libexec/sbxr/initramfs.cpio`.

The production root contains no guest executable, host units, masks or sbxr tmpfiles rule. The transitional amd64-only shutdown hook remains. PID 1 installs pristine host units under `/run/systemd`, including wants links for both the agent and proxy in all guests.

`tasks/test-vm` uses `SBXR_GUEST_ROOT` only for test probes, scripts and units. `SBXR_GUEST_UNITS` enables the test service, with no production default. Test overlay contents select a separate development path. The test uses the exact path returned by its preparation build. It never replaces or disables production agents.
