# Quickstart

Create a persistent Docker VM named `dev`. Run these commands on your physical host with a Docker CLI installed.
Use an unused VM name.

## Install

Supported runtimes are Apple Silicon on macOS 14.0 or newer and Linux amd64 with KVM and glibc 2.39
or newer (Ubuntu 24.04 LTS). Linux arm64 has build/load checks, not supported runtime coverage.

Install with Homebrew:

```sh
brew install albertsko/tap/sbxr
```

Alternatively, download the matching archive and `checksums.txt` from
[GitHub Releases](https://github.com/albertsko/sbxr/releases). Verify the archive's SHA-256 against
`checksums.txt`, extract the entire archive into a private prefix you own, and add its `bin` directory to
`PATH`. Preserve the archive's `bin/` and `libexec/sbxr/` directory layout. The payload includes the kernel,
initramfs, libkrun, and the macOS Keychain helper. Do not move the binary alone.
See [Licenses and source](../LICENSES.md) for bundled notices.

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
