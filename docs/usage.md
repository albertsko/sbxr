# Use a VM

## Install sbxr

Use Homebrew on macOS 14 or newer on Apple silicon, or Linux arm64 or amd64 with glibc 2.35 or newer. On Linux, check that your user can read and write `/dev/kvm`. Install your distribution's `e2fsprogs` and include `/usr/sbin` in `PATH`.

Run `brew install albertsko/tap/sbxr`, then `sbxr doctor`. To upgrade, use `brew update` and `brew upgrade albertsko/tap/sbxr`. For source builds, see [Development](development.md).

If the tap or default image is not available yet, build from source and run `sbxr add dev --from-registry ubuntu:26.04`. This image does not include Docker.

## Install an image

`sbxr add dev` pulls `ghcr.io/albertsko/sbxr-docker:latest`. You can also choose another native Linux image. Each command creates a separate stopped VM.

```sh
sbxr add ubuntu --from-registry ubuntu:26.04
sbxr add local --from-docker myapp:dev
sbxr add offline --archive image.tar
```

Use `--from-podman` for a local Podman image or `--archive -` for an OCI archive or Docker save stream on stdin. `--image REF` tries the registry, Docker, then Podman. Use an explicit local source to avoid registry requests.

## Select and inspect a VM

```sh
sbxr ls
sbxr use dev
sbxr start
sbxr status
sbxr logs -f
```

`use` saves a default without starting it. An explicit name overrides the default for one command. With no selection, you can omit the name if only one VM exists.

Press Ctrl+C to stop following the console. If the workload exits, check `sbxr status` before restarting. The VM can still be running. Use `sbxr sh` for a shell or `sbxr exec -- COMMAND` to run a program directly, even on images without a shell.

Run `sbxr doctor` to check the host. An idle daemon need not be running. Use `--json` with `doctor`, `ls`, or `status` for scripts.

## Back up or remove a VM

```sh
sbxr stop dev
sbxr export dev backup.tar.zst
sbxr import backup.tar.zst restored
sbxr status restored
```

Keep the backup private. It contains guest files and applied settings, not a container image. The restored VM starts out stopped, with autostart disabled and credential grants removed.

`sbxr rm dev` permanently deletes the stopped VM and its disk. It leaves the source image intact.
