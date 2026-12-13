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

## Linux KVM candidates

Use native Linux arm64 or amd64 with glibc 2.35 or newer. Your user needs read and write access to `/dev/kvm`. If you just joined the `kvm` group, start a new login session before testing. The systemd user manager also needs the new group membership for login activation. Use a stable installation path when enabling autostart.

On Ubuntu 22.04, install `build-essential`, `pkg-config`, `git`, `bc`, `bison`, `flex`, `libelf-dev`, `libssl-dev`, `perl`, `curl`, `ca-certificates`, `xz-utils`, `e2fsprogs`, and `jq`. Keep `mke2fs` and `debugfs` on `PATH`. Build from the repository root:

```sh
mise install go rust
mise run kernel-linux
mise run libkrun
sha256sum bin/components/*
```

[`kernel-linux`](tasks/kernel-linux) builds `Image` on arm64 and ELF `vmlinux` on amd64. [`libkrun`](tasks/libkrun) builds `libkrun.so` on Linux. Record the SHA-256 values of these two files. Set `LINUX_KERNEL_SHA256` and `LINUX_LIBKRUN_SHA256` to the expected values before running:

```sh
mise run package-linux
mise run acceptance-linux smoke
```

[`package-linux`](tasks/package-linux) checks the component hashes, native dependencies and glibc symbol versions. It creates the candidate and a synthetic upgrade baseline in `bin/package/`. Extract the entire `sbxr/` directory and run `sbxr/bin/sbxr doctor`. The library and guest files must stay in `sbxr/libexec/sbxr/`.

[`acceptance-linux`](tasks/acceptance-linux) checks the extracted packages without rebuilding them. Smoke tests cover native context setup, VM boot, commands, locking, shutdown, offline restart, and backup restoration. For the full suite, install the Docker CLI and supply the matching native `bin/sbxr-docker.{tar,digest,packages.tsv}` files. Run `mise run acceptance-linux full`. The CLI connects only to a disposable guest Docker daemon.

Run `mise run homebrew-linux` to test the same archives in a temporary Linux Homebrew prefix. This task downloads a pinned Homebrew and its portable Ruby, then isolates tap installation, upgrade and removal from the network using unprivileged user namespaces. It compares installed files with both archives and runs `doctor` on both versions. The Linux formula uses the host's `e2fsprogs`.

### Linux arm64 on Apple silicon

On a Mac with nested virtualization support, install Lima with the `vz` driver. Run `mise run components` first to prepare the verified arm64 kernel. Then run:

```sh
mise run linux-local smoke
mise run linux-local full
```

[`linux-local`](tasks/linux-local) uses a disposable Ubuntu 22.04 VM with six CPUs, 10 GiB of RAM, a 40 GiB sparse disk, and no host mounts. It copies tracked source files from the working tree and the verified kernel. Full mode also copies the local Docker image and inventory. The task returns packages and test records to `bin/package/` and removes the VM. Run one hardware suite at a time to avoid CPU contention during nested boots.

### GitHub hardware acceptance

The [Linux KVM workflow](.github/workflows/linux-kvm.yml) checks KVM access on Ubuntu 22.04 and packages the amd64 baseline and candidate once. In parallel, [`image-ci`](tasks/image-ci) uses a Docker Buildx container builder to produce a fresh OCI archive and package inventory. No image is pushed.

Six jobs test the shared archives. To repeat one suite on a Linux KVM host, pass `vm`, `network`, `docker`, `daemon`, `credentials`, or `backup` to `mise run acceptance-linux`. Only the local `docker` suite needs the image files. For example:

```sh
mise run acceptance-linux vm
```

The hosted `credentials` job also tests guest HTTPS requests in private network and mount namespaces. The hosted `daemon` job checks login and logout with a disposable systemd user and the Docker image. These extra checks require a disposable runner with passwordless `sudo`. Local `full` runs do not change host accounts.

Download `linux-amd64` and the `results-*` artifacts from the workflow run for the tested packages, environment, hashes, and Go test events. The [final check](scripts/ci/verify-suites.sh) compares package hashes and checks the combined results against the [suite assignments](cmd/sbxr-suites/main.go). Missing, duplicate, skipped, or unexpected top-level tests fail verification.

These are integration tests, not independent component releases or permission to promote a package. [SBXRv2.md](SBXRv2.md) defines the release requirements.

## Release rehearsal

The branch has no tag publisher. A rehearsal creates local files only. It does not create tags, write to a registry, change the public tap, or grant permission to publish.

1. Use a clean, reviewed checkout on an Apple silicon Mac with nested virtualization, the prerequisites above, GitHub CLI read access, and the pinned arm64 kernel, its `bin/kernel-lts/.config` and the matching macOS library and headers. Run `mise run components` first.
2. Select a successful [Linux KVM](.github/workflows/linux-kvm.yml) run for exactly this commit. Download before its native images expire after two days. The workflow builds the amd64 kernel and library in separate jobs. It assembles the Ubuntu image index from native arm64 and amd64 Buildx exports before testing the amd64 package.
3. Run `mise run rehearse RUN_ID` with the numeric run ID. The task runs macOS acceptance and disposable Linux arm64 acceptance against the same index. It does not use or overwrite `bin/sbxr-docker.tar`. Both local suites require real virtualization and private Homebrew installation.
4. Preserve `bin/rehearsal/run-RUN_ID/` and the printed SHA-256 of `SHA256SUMS` separately. The directory includes the three unchanged host archives, five component candidates with recipes, both native image exports, index, inventories, source archives, acceptance records and a preview formula. To check a copy, compare the top-level checksum with the saved value first, then run `shasum -a 256 -c SHA256SUMS` inside the directory.

[`rehearsal-stage`](tasks/rehearsal-stage) repeats the local verification and staging step without rebuilding or rerunning the guests. It rejects existing output directories. A failed stage leaves the inputs available for diagnosis. [`sbxr-tap rehearse`](packaging/homebrew/formula.go) renders future download URLs only. Stable rendering rejects prereleases and requires a higher version than the existing formula.

The baseline is synthetic until a previous host release exists. The isolated registry fixture serves the exact index and native blobs, not a public `latest` tag. The image inventory records binary and source package versions and available notices, not the full source of every distribution package. A local checksum is not an authenticated approval or a retention service. Keep publication disabled until a trusted publisher verifies signed evidence, resolves outstanding notices and sources, and provides durable historical access and source fulfillment for at least three years.

## Project history

We moved the previous implementation to the private [sbxr-archive](https://github.com/albertsko/sbxr-archive) repository. That implementation is deprecated. Its architecture and behavior do not constrain the new design.
