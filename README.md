<div align="center"><h3>sbxr</h3></div>

Turn any OCI image into a persistent Linux microVM on macOS Apple Silicon and Linux KVM.
The v0.2.0 default image, `ghcr.io/albertsko/sbxr-docker`, provides Ubuntu and Docker.

On Apple Silicon macOS, install with Homebrew:

```sh
brew install albertsko/tap/sbxr
```

On Linux amd64, [download, verify, and extract the release archive](docs/quickstart.md#linux-amd64).

After installation:

```sh
sbxr daemon install
sbxr doctor
sbxr vm create dev
sbxr vm start dev
eval "$(sbxr env dev)"
docker run --rm hello-world
```

Release archives are also available. See the [Quickstart](docs/quickstart.md) for installation and cleanup.

- [CLI reference](docs/cli.md)
- [Credentials and container trust](docs/credentials.md)
- [Lifecycle operation](docs/lifecycle.md)
- [VM export and import](docs/archives.md)
- [Exit codes](docs/exit-codes.md)
- [Known bugs](docs/known-bugs.md)
- [Licenses and source](LICENSES.md)
- [Contributing](CONTRIBUTING.md)
