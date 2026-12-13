<div align="center"><h3>sbxr</h3></div>

Install a native Linux OCI image once and run it as a persistent local microVM. The VM boots from its own disk without a registry, host container engine, or image cache.

## Local development on Apple silicon

Use macOS 14 or newer with Xcode Command Line Tools, [mise](https://mise.jdx.dev/), and Homebrew `e2fsprogs`, `jq`, and `coreutils`. Put the `coreutils` `gnubin` directory on `PATH` for GNU `timeout`. The image installer looks for `mke2fs` and `debugfs` in the installed formula, on `PATH`, then in `/opt/homebrew/opt/e2fsprogs/sbin`.

```sh
mise install
mise run libkrun
mise run kernel
mise run runtime
mise run kernel-lts
bin/sbxr doctor
```

`kernel` fetches a checksum-verified bootstrap kernel. `kernel-lts` uses a disposable Alpine VM to build Linux from the pinned kernel.org source. It needs network access, 4 virtual CPUs, and 6 GiB of memory. Keep the executable, `libkrun.dylib`, `Image`, and `initramfs.cpio` together in `bin/`.

## Try a VM

Use an explicit image while the default image is unpublished. The Ubuntu base image in this example does not include Docker.

```sh
bin/sbxr add dev --from-registry ubuntu:26.04
bin/sbxr config dev --cpu 2 --mem 2GiB --egress none
bin/sbxr start dev
bin/sbxr exec dev -- cat /etc/os-release
bin/sbxr sh dev
bin/sbxr stop dev
```

`add` leaves the VM stopped. `stop` preserves its disk. `rm dev` permanently deletes it. A workload can exit without stopping the VM. Use `status dev`, `logs dev`, or `exec dev -- COMMAND` to inspect it.

Use `--archive FILE` for an offline OCI image archive or Docker save stream. Use `export dev FILE` and `import FILE NEW_NAME` for stopped VM backups. A VM backup is a private format, not a container image. It includes guest data and may contain sensitive files.

## Verification

```sh
mise run ci
mise run e2e
```

`ci` runs local checks and race tests. `e2e` rebuilds and signs the CLI and boots real VMs using isolated state. The relay tests use disposable services, not your Docker daemon or SSH keys.

### Test the Docker image locally

After building the LTS kernel, install `uv`, a local Python 3.11 or newer available to `uv` offline, and the Homebrew `docker` and `docker-buildx` packages. You do not need a host Docker daemon.

```sh
mise run image-local
mise run e2e -run TestDockerService
```

[`image-local`](tasks/image-local) runs Buildx against a disposable VM, not the current Docker context. On the first build it creates a seed VM from Ubuntu. Later builds use the previous archive as the builder. Both paths build [`images/Dockerfile`](images/Dockerfile) with a fresh base and current packages. The task writes `bin/sbxr-docker.tar`, `bin/sbxr-docker.digest`, and `bin/sbxr-docker.packages.tsv`. While the archive and LTS kernel are present, `mise run e2e` also checks systemd, nested TCP and UDP publishing, and persistence across restarts with guest egress disabled.

To try the image manually, use `bin/sbxr add dev --archive bin/sbxr-docker.tar` instead of the Ubuntu `add` command above. Run `bin/sbxr config dev --docker` while stopped to enable the relay. Pass the `docker_host` value from `bin/sbxr config dev --json` to `docker --host`. Docker bind mounts refer to guest paths.

## Local macOS candidate

After building the components and Docker image, run:

```sh
mise run components
mise run package
mise run package-check
mise run acceptance
```

[`components`](tasks/components) checks local kernel and library artifacts against the `LOCAL_*` pins in [`mise.toml`](mise.toml). These pins identify specific local builds, not releases. A new source build may have different bytes. Verify the new build and assign a new local revision and checksum before using it. Never bypass a checksum failure.

[`package`](tasks/package) builds the CLI and guest, signs the CLI ad hoc, and assembles `bin/package/sbxr-darwin-arm64.tar.gz` with the verified components, a manifest, and license files. It also packages the same source with an earlier version for upgrade tests. This baseline is not a historical release. [`package-check`](tasks/package-check) checks both archives, their signatures and entitlements, and runs `doctor` after extraction.

[`acceptance`](tasks/acceptance) uses an isolated copy of Homebrew from `/opt/homebrew` with local copies of the installed `e2fsprogs` kegs. It installs the baseline, upgrades during an active VM session, compares installed runtime files with the archive, runs the hardware tests, and uninstalls both versions. It does not rebuild the candidates or change your Homebrew installation. Required tests cannot skip. Results and build details go to `bin/package/acceptance.jsonl` and `bin/package/acceptance-build.txt`.

The [quickstart test](e2e/quickstart_test.go) runs `add dev` in the test process against an isolated HTTPS registry. The installed CLI checks the digest and settings, boots the VM, and verifies the package inventory and offline restart. This does not test a published GHCR image or modify system trust.

To try the formula separately, run `mise run homebrew-local`. Use the printed absolute `sbxr` path. The private prefix remains under `bin/homebrew.*`. Stop its VMs before removing it.

[SBXRv2.md](SBXRv2.md) defines the full requirements. This candidate targets macOS arm64 only. It is not a public release or a complete source and license distribution.

## Project history

We moved the previous implementation to the private [sbxr-archive](https://github.com/albertsko/sbxr-archive) repository. That implementation is deprecated. Its architecture and behavior do not constrain the new design.
