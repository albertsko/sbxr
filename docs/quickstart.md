# Quickstart

Create a persistent Docker VM named `dev`. Run these commands on your physical host with a Docker CLI installed.
Use an unused VM name.

## Install

Supported runtimes are Apple Silicon on macOS 14.0 or newer and Linux amd64 with KVM and glibc 2.39
or newer (Ubuntu 24.04 LTS). Linux arm64 has build/load checks, not supported runtime coverage.

### Apple Silicon macOS

Install with Homebrew on Apple Silicon macOS:

```sh
brew install albertsko/tap/sbxr
```

### Linux amd64

Choose a version from [GitHub Releases](https://github.com/albertsko/sbxr/releases).
Replace `RELEASE_VERSION` below with the version number without the leading `v`.
Run the download commands in an empty directory:

```sh
version=RELEASE_VERSION
archive="sbxr_${version}_linux_amd64.tar.gz"
release_url="https://github.com/albertsko/sbxr/releases/download/v${version}"
curl --fail --location --remote-name "$release_url/$archive"
curl --fail --location --remote-name "$release_url/checksums.txt"
awk -v archive="$archive" '$2 == archive' checksums.txt | sha256sum --check --strict
```

Continue only if the checksum command succeeds and prints the archive name followed by `OK`.
Extract the entire archive into a private prefix you own, then add its `bin` directory to `PATH`:

```sh
prefix="$HOME/.local/opt/sbxr-$version"
mkdir -p "$prefix"
tar -xzf "$archive" -C "$prefix"
export PATH="$prefix/bin:$PATH"
```

Add the same `PATH` setting to your shell startup file for future terminals.
The Linux archive contains `bin/sbxr`, `libexec/sbxr/kernel`, `libexec/sbxr/initramfs.cpio`,
`libexec/sbxr/libkrun.so.1`, `LICENSE.md`, `LICENSES.md`, and `THIRD-PARTY-NOTICES/`.
Preserve the archive's directory layout. Do not move the binary alone.
The macOS archive uses `libkrun.1.dylib` and includes the Keychain helper on macOS only.
See [Packaging](../packaging/README.md) for the release pipeline and
[Licenses and source](../LICENSES.md) for bundled notices.

## Install the service and check the host

```sh
sbxr daemon install
sbxr doctor
```

The per-user service manages VM starts and optional autostart at login. Doctor reports host, payload,
service, and DNS checks with suggested fixes. See [Lifecycle operation](lifecycle.md) for service details.

## Create and start a VM

```sh
sbxr vm create dev
sbxr vm start dev
sbxr vm ls
```

Creation pulls `ghcr.io/albertsko/sbxr-docker:latest` and installs it into a persistent disk.
Use `--image IMAGE` to choose another OCI image. Create does not start the VM or enable autostart.

## Run containers and open a shell

Set the Docker socket for the current host shell:

```sh
eval "$(sbxr env dev)"
docker run --rm hello-world
sbxr vm shell dev
```

Exit the guest shell to return to the physical host. The Docker environment selects this VM for subsequent
Docker commands. It does not start a stopped VM. See [Credentials and container trust](credentials.md)
before configuring secret injection.

## Export and import

Stop the VM before exporting it, then restore the archive under an unused name:

```sh
sbxr vm stop dev
sbxr vm export dev dev.tar.zst
sbxr vm import dev.tar.zst dev-copy
```

The imported VM is stopped. See [VM archives](archives.md) for compatibility, credential handling,
sparse disk costs, and recovery details.

## Clean up

Remove the stopped VMs when you no longer need them:

```sh
sbxr vm rm dev
sbxr vm rm dev-copy
unset DOCKER_HOST
```

Keep or remove `dev.tar.zst` separately. Removing a VM does not remove its exported archive.
See the [CLI reference](cli.md) for port publishing, execution, logs, and autostart.
