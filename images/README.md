# Guest images

This directory builds the three files a host VM boots, for `linux/arm64` and `linux/amd64`:

- `kernel`: the external kernel loaded by `krun_set_kernel`, built from a pinned kernel.org release.
- `initramfs.cpio`: the host-built static Go PID 1 that mounts the disks and starts systemd.
- `root.ext4`: the read-only root image.

## Build

```sh
mise run image:build                 # both architectures
mise run image:build --arch arm64    # one architecture
mise run image:build --print-dir     # package the host archive and resolve the image cache directory
mise run image:check-repro           # build twice in fresh BuildKit instances and compare hashes
```

The task needs `docker` with `buildx` and any Docker context. It creates a `docker-container` builder named `sbxr-image` that runs the pinned `BUILDKIT_IMAGE`. To use another builder, for example a standalone `buildkitd` added with `docker buildx create --driver remote`, set `BUILDX_BUILDER`. A foreign architecture builds under the builder's binfmt emulation.

Outputs go to `$XDG_CACHE_HOME/sbxr/deps/image/<key>/linux-<arch>/` (default `~/.cache`). `<key>` is the first 32 hex digits of a SHA-256 over local build inputs and pins: the files in `images/`, `tasks/image/build`, build tools, the pins, the host cpio digest, any test overlay and enabled test units, and the architecture. Both build and `--print-dir` package the same host archive. The key does not identify the live Ubuntu package selection. A cached directory is reused only when its `SHA256SUMS` still verifies. `--no-cache` uses a fresh builder and ignores the output cache. It rejects `BUILDX_BUILDER` so all exports reuse one package selection within the fresh builder.

Each output directory holds:

| File                | Content                                                                                               |
| ------------------- | ----------------------------------------------------------------------------------------------------- |
| `kernel`            | arm64: raw `Image` (`KRUN_KERNEL_FORMAT_RAW`, 0). amd64: ELF `vmlinux` (`KRUN_KERNEL_FORMAT_ELF`, 1). |
| `initramfs.cpio`    | Uncompressed `newc` archive.                                                                          |
| `root.ext4`         | Read-only ext4 root image without a journal, label `sbxr-root`.                                       |
| `packages.tsv`      | Binary/source identities, Built-Using, architecture and origin of every installed package.            |
| `kernel-NOTICE.txt` | Kernel license and historical corresponding-source attribution.                                       |
| `manifest.json`     | Kernel release, pins, `SOURCE_DATE_EPOCH`, rootfs tar hash, OCI image digest.                         |
| `SHA256SUMS`        | Hashes of the files above.                                                                            |

## Pins

[`packages.env`](packages.env) holds the guest Ubuntu base digest and exact Docker package versions, including epochs.
`mise.toml` holds kernel source/build/release pins, BuildKit and the Dockerfile frontend.
`KERNEL_EPOCH` sets `SOURCE_DATE_EPOCH` solely as the build's fixed normalization clock.
It does not select or identify Ubuntu packages.

[`docker.asc`](docker.asc) is Docker's [published release key](https://download.docker.com/linux/ubuntu/gpg),
reviewed on 2026-12-06 using `gpg --show-keys --with-fingerprint`:
`9DC858229FC7DD38854AE2D88D81803C0EBFCD88` (Docker Release, CE deb).
The signing subkey is `D3306A018370199E527AE7997EA0A9C3F273FCD8`.
The key is scoped to Docker's source with `Signed-By`, following
[Docker's apt installation instructions](https://docs.docker.com/engine/install/ubuntu/#install-using-the-apt-repository).
No Docker key is added to Ubuntu's trusted keyring.

Ubuntu packages, including the build-only `e2fsprogs`, come from live signed archives. `packages.tsv` records installed versions. `image:check-repro` is a manual comparison, not an acceptance test of today's archives. Different package sets need not produce identical bytes.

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
  Upgrades inherited packages, including phased updates, and rejects held packages or remaining upgrades.
  Index failures, expired/bad signatures and unresolved exact versions fail the build.
- Installs exact versions of `docker-ce`, `docker-ce-cli`, `containerd.io` and `docker-buildx-plugin`
  from Docker's live signed resolute archive. The manifest checks installed Docker versions, including epochs.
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

The task exports the stage with the BuildKit `tar` exporter, which sets every file time to `SOURCE_DATE_EPOCH`. It also exports the same stage as an OCI layout with `rewrite-timestamp=true` and records its digest in `manifest.json`. The stage `root-ext4` then converts the tar inside a Linux build container: `mke2fs -d rootfs.tar` from `e2fsprogs` with `libarchive13t64`, with fixed `-U`, `-E hash_seed=`, and `E2FSPROGS_FAKE_TIME`. `sbxr-build rootfs-verify /run/sbxr-in/rootfs.tar /out/root.ext4` then compares every tar entry with the ext4 image (type, mode with setuid bits, owner, size, mtime, device numbers, xattrs, and hardlinks). It also requires empty regular `/etc/machine-id`, `/etc/hostname`, and `/etc/resolv.conf` files. PID 1 binds the runtime hostname `sbxr` and resolver configuration over the lower placeholders. `e2fsck -fn` checks the file system.

`mke2fs -d <tar>` imports only the `security.capability` and `gnu.translator` xattrs (`misc/create_inode_libarchive.c`, `set_inode_xattr_tar`, unchanged from 1.47.2 to 1.47.4). It drops POSIX ACLs and every other xattr. The only other xattrs in the image are the ACLs on `/var/log/journal`. The build removes them, and `systemd-tmpfiles` sets them again at boot on the writable `/var` overlay. If a future package adds another xattr, `sbxr-build rootfs-verify` fails the build.

## Kernel

The [guest kernel](../docs/guest-kernel.md) uses a pinned binary release archive selected by guest architecture.
The image builder verifies the archive digest, members, format and config before exposing the staged files
through the read-only BuildKit named context `guest-kernel` for boot export only.
The external initramfs contains no modules.
Boot, networking, confinement and Docker features are built in.

The root image contains no loadable modules, module metadata or indexes, `System.map*`, or `/boot/config-*`.
The `kmod` package is omitted because these features are built in.
Read `/proc/config.gz` to inspect the running kernel. `packages.tsv` describes installed packages only.
The image output keeps `kernel-NOTICE.txt` and does not export a `kernel.modules.builtin` sidecar.

`manifest.json` keeps `kernel_release` and the existing image fields. It adds `kernel_version`, `kernel_revision`, `kernel_source_sha256` (upstream source), `kernel_archive_sha256` (target binary archive), `kernel_payload_sha256` (the installed `kernel`), `kernel_config_sha256` (resolved config), and `kernel_source_archive_url` and `kernel_source_archive_sha256` (complete corresponding source). Digests are lowercase SHA-256 hex with no prefix.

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

`tasks/test-vm` uses `SBXR_GUEST_ROOT` only for test probes, scripts and units. `SBXR_GUEST_UNITS` enables the test service, with no production default. The image key hashes this test overlay separately from the host cpio. It never replaces or disables production agents.
