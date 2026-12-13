# Development

Install [mise](https://mise.jdx.dev/) and run commands from the repository root.

## Build on Apple silicon

Install Xcode Command Line Tools and Homebrew packages `e2fsprogs`, `jq`, and `coreutils`. The LTS kernel build uses a disposable VM with network access, 4 CPUs, and 6 GiB of memory.

```sh
export PATH="$(brew --prefix coreutils)/libexec/gnubin:$PATH"
mise install
mise run libkrun
mise run kernel
mise run runtime
mise run kernel-lts
export PATH="$PWD/bin:$PATH"
sbxr doctor
```

Keep `sbxr`, `libkrun.dylib`, `Image`, and `initramfs.cpio` together in `bin/`.

## Build on Linux

Check read and write access to `/dev/kvm`. On Ubuntu 22.04, install `build-essential`, `pkg-config`, `git`, `bc`, `bison`, `flex`, `libelf-dev`, `libssl-dev`, `perl`, `curl`, `ca-certificates`, `xz-utils`, `e2fsprogs`, and `jq`. Put `mke2fs` and `debugfs` on `PATH`.

```sh
mise install go rust
mise run kernel-linux
mise run libkrun
sha256sum bin/components/*
```

For a local build, review the hashes and export `LINUX_KERNEL_SHA256` for `Image` (arm64) or `vmlinux` (amd64) and `LINUX_LIBKRUN_SHA256` for `libkrun.so`. Local hashes are not release pins.

```sh
mise run package-linux
mise run acceptance-linux smoke
tar -xzf "bin/package/sbxr-linux-$(go env GOARCH).tar.gz" -C bin/package
export PATH="$PWD/bin/package/sbxr/bin:$PATH"
sbxr doctor
```

Keep the extracted directory intact. The CLI loads files from `libexec/sbxr/`.

## Check changes

Run `mise install` and `mise run ci` for formatting, lint, tests, and builds. For real VM tests, run `mise run e2e` on macOS or `mise run acceptance-linux full` on Linux. The full Linux suite needs the Docker CLI and matching native image archive, digest, and inventory.

On macOS, install `uv`, an offline Python 3.11+ interpreter, `docker`, and `docker-buildx`. Run `mise run image-local` and `mise run e2e -run TestDockerService`. To try the image, run `sbxr add docker --archive bin/sbxr-docker.tar`, then `sbxr config docker --docker`.

## Import boundaries

Keep command entry points thin. Host and guest code cannot import each other. `internal/proto` and `pkg/debug` import neither. `internal/build` imports only its own tree and the standard library. Only `cmd/sbxr-build` may import it from outside that tree. See the [boundary test](../internal/build/imports_test.go).

## Change tools and CI

- Add tools to `[tools]` in [mise.toml](../mise.toml). Keep version variables, revisions, and checksums in `[env]`.
- When adding a Go module, run `golangci-lint linters` and check for a matching linter.
- Put executable tasks in `tasks/` with `#MISE` descriptions. Keep workflow logic in tasks or `scripts/ci/`. Pin third-party actions to full commit SHAs.
