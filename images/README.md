# Guest images

This directory builds the three files a host VM boots, for `linux/arm64` and `linux/amd64`:

- `kernel`: the external kernel loaded by `krun_set_kernel`, built from a pinned kernel.org release.
- `initramfs.cpio`: a small BusyBox initramfs that mounts the disks and starts systemd.
- `root.ext4`: the read-only root image.

## Build

```sh
mise run image:build                 # both architectures
mise run image:build --arch arm64    # one architecture
mise run image:build --print-dir     # print the output directories without building
mise run image:check-repro           # build twice in fresh BuildKit instances and compare hashes
```

The task needs `docker` with `buildx` and any Docker context. It creates a `docker-container` builder named `sbxr-image` that runs the pinned `BUILDKIT_IMAGE`. To use another builder, for example a standalone `buildkitd` added with `docker buildx create --driver remote`, set `BUILDX_BUILDER`. A foreign architecture builds under the builder's binfmt emulation.

Outputs go to `$XDG_CACHE_HOME/sbxr/deps/image/<key>/linux-<arch>/` (default `~/.cache`). `<key>` is the first 32 hex digits of a SHA-256 over every build input: the files in `images/`, `tasks/image/build`, the pins, the guest files (see below), and the architecture. A cached directory is reused only when its `SHA256SUMS` still verifies. `--no-cache` ignores both the output cache and the BuildKit cache.

Each output directory holds:

| File                     | Content                                                                                               |
| ------------------------ | ----------------------------------------------------------------------------------------------------- |
| `kernel`                 | arm64: raw `Image` (`KRUN_KERNEL_FORMAT_RAW`, 0). amd64: ELF `vmlinux` (`KRUN_KERNEL_FORMAT_ELF`, 1). |
| `initramfs.cpio`         | Uncompressed `newc` archive.                                                                          |
| `root.ext4`              | Read-only ext4 root image without a journal, label `sbxr-root`.                                       |
| `packages.tsv`           | Package, version, and architecture of every installed package.                                        |
| `kernel.modules.builtin` | Modules built into the kernel.                                                                        |
| `manifest.json`          | Kernel release and format, pins, `SOURCE_DATE_EPOCH`, rootfs tar hash, OCI image digest.              |
| `SHA256SUMS`             | Hashes of the files above.                                                                            |

## Pins

`mise.toml` holds the Ubuntu base image digest, apt snapshot timestamp, kernel source/build/release pins, e2fsprogs, BuildKit, Dockerfile frontend, TLS bootstrap CA bundle, and version and per-architecture SHA-256 of each Docker `.deb`. The root image's `SOURCE_DATE_EPOCH` is the snapshot timestamp. The kernel has its own pinned epoch.

## Root image

`images/Dockerfile` stage `rootfs`:

- Starts from `UBUNTU_IMAGE`. Apt resolves Ubuntu packages against `UBUNTU_SNAPSHOT` through a loopback HTTP relay. Apt verifies the signed indexes and package hashes, including when the relay serves cached metadata. `APT::Update::Error-Mode=any` makes any failed source fail the build.
- The relay uses the bootstrap CA bundle verified against `CA_BUNDLE_SHA256` for upstream HTTPS.
  On a pool download failure it tries the same package from the architecture-specific Ubuntu archive, then Launchpad.
  A cold index cache still needs the snapshot service. The image gets its own `ca-certificates` from the pinned package set.
  Cached metadata remains subject to Ubuntu archive signature and index hash verification.
  Apt checks package bytes against the authenticated snapshot index, regardless of the download server.
  If no source serves the authenticated package, the build fails rather than selecting a replacement version or digest.
- `apt --snapshot` does not cover `download.docker.com`. BuildKit downloads `docker-ce`, `docker-ce-cli`, `containerd.io`, `docker-buildx-plugin`, and `docker-compose-plugin` with `ADD --checksum` against their `*_SHA256_LINUX_<ARCH>` pins. The build then checks each package's name, version, and architecture with `dpkg-deb`.
- Adds `systemd`, `systemd-sysv`, `kmod`, `nftables`, `iptables`, `ca-certificates`, and `qemu-user` with `qemu-user-binfmt`.
  It also adds `e2fsprogs` (the initramfs checks and formats the data disk with it), `udev`, `dbus`,
  `apparmor` (Docker loads its `docker-default` profile), and `procps` (`docker top` runs `ps`).
  Packages are installed without recommends. The QEMU emulators are static and registered with the `F` flag,
  so foreign-architecture containers work in any mount namespace.
  The build fails if an emulator is dynamic or a registration lacks `F`.
- In the same step, removes apt lists and caches, apt and dpkg logs, `/usr/sbin/policy-rc.d`, the official image's `/etc/apt/apt.conf.d/docker-*`, `/var/lib/dbus/machine-id`, and leaves `/etc/machine-id` empty.
- Sets `multi-user.target` as the default and creates the `/sbxr/data` mount point.
- Moves `/root` to `/var/roothome` and `/home` to `/var/home` and leaves symlinks, as Fedora CoreOS does, so home directories are writable and persistent. `/etc/tmpfiles.d/home.conf` replaces systemd's `Q /home` entry, which fails on the symlink.

The task exports the stage with the BuildKit `tar` exporter, which sets every file time to `SOURCE_DATE_EPOCH`. It also exports the same stage as an OCI layout with `rewrite-timestamp=true` and records its digest in `manifest.json`. The stage `root-ext4` then converts the tar inside a Linux build container: `mke2fs -d rootfs.tar` from the pinned `e2fsprogs` with `libarchive13t64`, with fixed `-U`, `-E hash_seed=`, and `E2FSPROGS_FAKE_TIME`. `sbxr-build rootfs-verify /run/sbxr-in/rootfs.tar /out/root.ext4` then compares every tar entry with the ext4 image (type, mode with setuid bits, owner, size, mtime, device numbers, xattrs, and hardlinks). It also requires an empty `/etc/machine-id` and `/etc/hostname` set to `sbxr`, a name without a dot, so Go resolvers in the guest derive no DNS search domain. `e2fsck -fn` checks the file system.

`mke2fs -d <tar>` imports only the `security.capability` and `gnu.translator` xattrs (`misc/create_inode_libarchive.c`, `set_inode_xattr_tar`, unchanged from 1.47.2 to 1.47.4). It drops POSIX ACLs and every other xattr. The only other xattrs in the image are the ACLs on `/var/log/journal`. The build removes them, and `systemd-tmpfiles` sets them again at boot on the writable `/var` overlay. If a future package adds another xattr, `sbxr-build rootfs-verify` fails the build.

## Kernel

The [guest kernel](../docs/guest-kernel.md) uses a pinned binary release archive selected by guest architecture.
The image builder verifies the archive digest, members, format and config before exposing the staged files
through the read-only BuildKit named context `guest-kernel`. The external initramfs contains no modules.
Boot, networking, confinement and Docker features are built in.

The root image keeps `kmod`, Kbuild's `modules.builtin` and `modules.builtin.modinfo`, and the indexes generated by `depmod` under `/usr/lib/modules/<release>/`. `modprobe --show-depends overlay` resolves a builtin without loading a `.ko` file. `/boot/config-<release>` and `/boot/System.map-<release>` match this kernel. Read `/proc/config.gz` to inspect the running kernel. `packages.tsv` describes installed packages only.

`manifest.json` keeps `kernel_release`, `kernel_format` and the existing image fields. It adds `kernel_version`, `kernel_revision`, `kernel_source_sha256` (upstream source), `kernel_archive_sha256` (target binary archive), `kernel_payload_sha256` (the installed `kernel`), `kernel_config_sha256` (resolved config), and `kernel_source_archive_url` and `kernel_source_archive_sha256` (complete corresponding source). Digests are lowercase SHA-256 hex with no prefix.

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
- `sbxr.data_init=blank`: allows formatting the data disk. The host passes it only while its state marks the current data disk file as created and not yet booted to readiness. The initramfs formats the disk only when this parameter is set **and** the disk is blank: no ext4 superblock, and its first and last MiB are all zero bytes. It never formats an ext4 disk, a disk with other content, or a corrupt disk. Passing the parameter for an existing ext4 disk is harmless.

Boot steps in `images/initramfs/init`:

1. Mount `/proc`, `/sys`, and `devtmpfs`. The guest kernel needs no initramfs modules.
2. Mount the root disk read-only at `/sysroot`.
3. If the data disk is ext4, run `e2fsck -p` from the root image. Exit code 4 or higher stops the boot. If it is not ext4, format it only under the rule above, otherwise stop the boot.
4. Mount the data disk at `/sbxr/data` and check `layout` (current version `1`; a different version stops the boot).
5. Mount overlays on `/etc` and `/var`, with the root image as the lower layer and `upper` and `work` directories on the data disk. The options are `index=off,metacopy=off,xino=off,redirect_dir=nofollow`, so an upper layer stays valid when an upgrade replaces the root image.
6. Bind `/sbxr/data/docker` to `/var/lib/docker` and `/sbxr/data/containerd` to `/var/lib/containerd`, so both stores are on ext4 and not on the overlay.
7. Move `/dev`, `/proc`, and `/sys` into the new root and `switch_root` to `/sbin/init` (systemd).

On any error the initramfs prints `sbxr-init: error: <reason>` on the console and stops the VM. AMD64 reboots through i8042 because libkrun does not expose an ACPI power-off device. Other architectures power off.

The AMD64 guest root also installs `sbxr-poweroff-reset` as a systemd shutdown hook. After systemd completes a clean power-off transaction and unmounts the filesystems, the hook converts the unsupported platform power-off into an i8042 reboot so the host VMM process exits.

Data disk layout (version 1):

```text
/sbxr/data/layout          "1"
/sbxr/data/etc/{upper,work}
/sbxr/data/var/{upper,work}
/sbxr/data/docker          bound to /var/lib/docker
/sbxr/data/containerd      bound to /var/lib/containerd
```

systemd generates `/etc/machine-id` on the first boot and keeps it in the `/etc` upper layer, so each data disk gets its own ID and keeps it across root image upgrades.

## Guest agent hook

The guest agent and its units are not built here yet. To add files to the root image, set `SBXR_GUEST_ROOT` to a directory. The build copies its tree onto `/` as `root:root`, keeping file modes, for example:

```text
$SBXR_GUEST_ROOT/usr/libexec/sbxr/sbxr-guest
$SBXR_GUEST_ROOT/usr/lib/systemd/system/sbxr-guest.service
```

Set `SBXR_GUEST_UNITS` to a space-separated list of units to enable with `systemctl enable`. Both variables change the cache key.
