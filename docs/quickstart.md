# Quickstart

These instructions describe v0.1. The v0.2 development branch currently exposes only help and version.

This walkthrough creates a Docker host VM named `dev`. Start with an unused host name and a working Docker CLI. Run the commands on your physical host.

## Install

Supported runtimes are Apple Silicon on macOS 14.0 or newer and Linux amd64 with KVM and glibc 2.39
or newer (Ubuntu 24.04 LTS). Older glibc is unsupported and may fail to load. Linux arm64 has build/load
checks, not supported runtime coverage.

Choose the matching release archive. Verify its SHA-256 against the release checksums, extract the entire
archive into a private prefix you own, and add its `bin` directory to `PATH`. Do not move the binary alone.
The host-only layout is:

```text
bin/sbxr
libexec/sbxr/initramfs.cpio
libexec/sbxr/libkrun.1.dylib       (macOS)
libexec/sbxr/sbxr-keychain-helper (macOS)
libexec/sbxr/libkrun.so.1          (Linux)
```

Alternatively, install with `brew install albertsko/tap/sbxr`. Homebrew maintains the same relative layout.

The first boot downloads and verifies the compiled guest digest from public GHCR. Later boots use the verified
cache offline. `sbxr doctor` reports the selected digest and cache state without downloading.
`sbxr guest upgrade` downloads and selects the newest compatible guest. Running workers keep their old guest.
Restart the host to apply the selection. Missing or damaged cached files require connectivity on the next boot.

## Initialize and create the VM

<!-- quickstart: init foreground -->

```sh
sbxr init --yes
```

<!-- quickstart: doctor foreground -->

```sh
sbxr doctor
```

<!-- quickstart: create foreground -->

```sh
sbxr host create dev --yes
```

The first host becomes `default_host`. Creation registers the Docker context `sbxr-dev` but does not change Docker's current context. A new host file contains `presets: [registries]`, which allows image pulls. If `hosts/dev.yaml` already exists, `host create` uses it as-is, without adding the preset. The default `ca_key_store` is already `file`, so you do not need a host file before creation.

## Run and inspect containers

Use the explicit context. The public examples use Docker Hub. For a private registry, set `HELLO_IMAGE`, `NGINX_IMAGE`, and `CURL_IMAGE` to equivalent images in that registry.

<!-- quickstart: context foreground -->

```sh
docker --context sbxr-dev run --rm "${HELLO_IMAGE:-hello-world}"
```

Or set the context for the current shell only:

<!-- quickstart: environment foreground -->

```sh
eval "$(sbxr env dev)"
docker context show
docker run --rm "${HELLO_IMAGE:-hello-world}"
```

<!-- quickstart: inspect foreground -->

```sh
sbxr host status dev
sbxr config show --effective --host dev
```

## Publish a loopback port

Leave nginx running in this terminal. If port 8080 is occupied, set `HTTP_PORT` to a free port allowed by the host port policy in both terminals.

<!-- quickstart: nginx background -->

```sh
docker --context sbxr-dev run --rm --name quickstart-nginx -p "${HTTP_PORT:-8080}:80" "${NGINX_IMAGE:-nginx}"
```

In a second terminal:

<!-- quickstart: loopback second-terminal -->

```sh
curl --fail "http://127.0.0.1:${HTTP_PORT:-8080}/"
sbxr host status dev
```

Stop nginx with Ctrl-C in the first terminal before continuing.

## Inspect and allow blocked egress

Choose a verified HTTPS endpoint outside the current allow rules. `HTTPS_URL` defaults to `https://example.com/`. For a private test server, include its public CA certificate as a regular file in your curl image and set `CURL_CA` to its path inside the image. This preserves certificate and hostname verification.

<!-- quickstart: deny expected-denial -->

```sh
docker --context sbxr-dev run --rm "${CURL_IMAGE:-curlimages/curl}" --fail --max-time 15 --cacert "${CURL_CA:-/run/sbxr/ca-bundle.pem}" "${HTTPS_URL:-https://example.com/}"
```

<!-- quickstart: denied foreground -->

```sh
sbxr egress denied --json
```

Check that the denial identifies your intended domain, then preview the narrow rule:

<!-- quickstart: preview foreground -->

```sh
sbxr egress allow --last --dry-run
```

<!-- quickstart: allow foreground -->

```sh
sbxr egress allow --last
```

<!-- quickstart: retry foreground -->

```sh
docker --context sbxr-dev run --rm "${CURL_IMAGE:-curlimages/curl}" --fail --max-time 15 --cacert "${CURL_CA:-/run/sbxr/ca-bundle.pem}" "${HTTPS_URL:-https://example.com/}"
```

## Resolve a file credential

Use only a synthetic token for this example. `cred test` resolves the value without displaying it and shows the header shape, here `Bearer <secret>`. Credential rules do not grant egress permission. See [Credentials and container trust](credentials.md) before using a real secret.

<!-- quickstart: credential foreground -->

```sh
token_file="$(sbxr config path)/example-token"
install -m 0600 /dev/null "$token_file"
printf '%s\n' "${EXAMPLE_TOKEN:-replace-me}" >"$token_file"
sbxr cred add example \
  --domain api.example.com \
  --header Authorization \
  --template 'Bearer {secret}' \
  --file "$token_file"
sbxr cred test example
rm "$token_file"
```

## Clean up

Interactive:

<!-- quickstart: remove-interactive alternative -->

```sh
sbxr host remove dev
```

For a noninteractive run, use this alternative instead:

<!-- quickstart: remove foreground -->

```sh
sbxr host remove dev --yes
```

## Reproduce the offline walkthrough

`mise run test:quickstart prepare` caches the three platform-specific images pinned in `e2e/quickstart/images.lock`. This is the only fixture step that needs public registry access. The runner needs the project Go tools, Docker CLI, `uv` with a local Python 3, and a free non-loopback TCP port 443. On an otherwise unused VM-capable host with no installed sbxr user service, run `mise run test:quickstart /absolute/path/to/archive.tar.gz TRUSTED_SHA256`. The gate does not download images or rebuild `sbxr`.

The fixture configures `dns.upstreams` in `config.yaml` and sets `registry_mirrors`, a temporary mirror IP `/32` allow rule, `ports.allow`, and `ca_key_store: file` in `hosts/dev.yaml` before creating the host. It pre-pulls curl and removes the mirror allow rule before the denial, since the registry and HTTPS fixture share a non-loopback IP. The fixture's authoritative DNS resolves the exact test domain. The private HTTPS server supplies its certificate chain. The client receives only the public CA. A public-internet smoke run uses the example defaults and is not release-gate evidence.
