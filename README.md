# sbxr

Run each Docker container in its own microVM on your machine. A named Ubuntu 26.04 LTS host VM runs Docker Engine. Each host VM has its own Docker Engine, disk, project shares, egress policy, and credential authority. The physical host runs one daemon for your user. Each VM uses libkrun with HVF on Apple Silicon or KVM on Linux. [VM worker](internal/host/vm/boot.go)

## How Docker runs a container

1. Select the named host's Docker context. Docker Engine in that VM owns images, writable layers, named volumes, and Docker networks. The default runtime is `sbxr`. [Engine configuration](packaging/guest/daemon.json)
2. The containerd shim requests a sibling VM from the physical-host daemon. The daemon selects its kernel, memory limit and devices. Both VMs run on the physical host. The workload VM boots a small initramfs and starts the OCI process with `crun`. The boot configuration is independent of Docker. [Shim](cmd/containerd-shim-sbxr-v2), [VM configuration](internal/host/vm/boot.go)
3. Docker resolves each mount source inside the engine VM. When the source is an approved project directory, the daemon attaches that directory directly with virtiofs. Edits appear on the physical host. Docker-managed files, writable layers and named volumes stay on the engine's ext4 disk. The shim serves their live contents to the workload through FUSE. A mounted Docker socket grants access to that engine. [Project devices](internal/host/project_devices.go), [filesystem server](cmd/containerd-shim-sbxr-v2/filesystem_linux.go)
4. Docker assigns each endpoint, IP address and published port. The shim connects the endpoint to the workload VM. Workloads use the named host's egress policy. Docker's embedded BuildKit runs Dockerfile build steps inside the engine VM. Use `--runtime=runc` for workloads that require the engine's PID or network namespace. Existing named hosts adopt the new default after an explicit OS upgrade. [Networking](cmd/containerd-shim-sbxr-v2/network_linux.go), [upgrade](internal/host/upgrade.go)

On macOS, the Docker data disk is `~/Library/Application Support/sbxr/hosts/<name>/data.raw`. The active Ubuntu disk is `os/root.raw` in the same directory. On Linux, look under `${XDG_CONFIG_HOME:-$HOME/.config}/sbxr/hosts/<name>/`. An approved project directory stays at its original physical path. Set `SBXR_HOME` to a short, absolute directory owned by your user with mode `0700` to isolate test state and sockets. [Path resolution](internal/host/paths.go)

## Install

Release archives target macOS arm64, Linux arm64, and Linux amd64. The following install commands require a published Stage 1 release. For an unreleased checkout, use the source build below. [Release configuration](.goreleaser.yaml)

On Apple Silicon, install the cask from the tap.

```sh
brew install --cask albertsko/tap/sbxr
```

The cask also installs the Docker CLI, Compose and Buildx. If the CLI cannot find the Homebrew plugins, link them into its user plugin directory.

```sh
plugins="${DOCKER_CONFIG:-$HOME/.docker}/cli-plugins"
mkdir -p "$plugins"
docker compose version >/dev/null 2>&1 || ln -s "$(brew --prefix)/bin/docker-compose" "$plugins/docker-compose"
docker buildx version >/dev/null 2>&1 || ln -s "$(brew --prefix)/bin/docker-buildx" "$plugins/docker-buildx"
```

On Linux, download the archive for your architecture and verify it against the release's `checksums.txt`. Extract the whole archive into a user-owned directory. Keep `runtime/` and `sbxr-vmm` next to `sbxr`. The user needs access to `/dev/kvm` and the Docker CLI. Install the Docker Compose and Buildx plugins for Compose and image builds. [Release assets](https://github.com/albertsko/sbxr/releases)

```sh
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "Unsupported Linux architecture" >&2; exit 1 ;;
esac
release="$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/albertsko/sbxr/releases/latest)"
tag="${release##*/}"
archive="sbxr_${tag#v}_linux_${arch}.tar.gz"
url="https://github.com/albertsko/sbxr/releases/download/$tag"
work="$(mktemp -d)"
(
  set -eu
  cd "$work"
  curl -fSLO "$url/$archive"
  curl -fSLO "$url/checksums.txt"
  awk -v file="$archive" '$2 == file {print; found=1} END {exit !found}' checksums.txt >selected.sha256
  sha256sum -c selected.sha256
  mkdir -p "$HOME/.local/lib/sbxr" "$HOME/.local/bin"
  tar -xzf "$archive" -C "$HOME/.local/lib/sbxr"
  ln -sfn "$HOME/.local/lib/sbxr/sbxr" "$HOME/.local/bin/sbxr"
)
export PATH="$HOME/.local/bin:$PATH"
```

## Run a sandbox

Install the per-user service to start the daemon at login and recover after a crash. You can also run `sbxr daemon` in a terminal. The CLI starts a detached daemon on demand when no daemon is listening. A direct Docker connection wakes a stopped VM while the daemon is running. [Daemon commands](cmd/sbxr/main.go)

```sh
sbxr service install
sbxr host create dev --share-ro "$PWD"
docker --context sbxr-dev run --rm -v "$PWD:/project:ro" -w /project alpine:3.22 ls
sbxr host list
```

Use separate host VMs for projects with different credentials or trust levels. Guest root, privileged containers, builds, and clients of the guest Docker socket share the authority of that host VM. New host VMs have no file shares. Use `--share-rw` when an agent should edit the project. Creating a host adds a Docker context and leaves the selected context alone. [Host configuration](internal/host/configure.go)

## Give an agent an API token

The host VM's settings directory is `~/Library/Application Support/sbxr/hosts/NAME` on macOS and `${XDG_CONFIG_HOME:-$HOME/.config}/sbxr/hosts/NAME` on Linux. Edit `egress.json` there. Policy changes apply to new connections. The preset includes Docker Hub, GitHub Container Registry, Quay and the Kubernetes registry. The Kubernetes registry can redirect pulls to regional storage. If a pull fails, `sbxr host audit NAME` shows the destination to add. Add the agent's API domain and any package registry that its installer uses. [Policy reader](internal/host/egress/rules.go)

Claude Code uses `ANTHROPIC_AUTH_TOKEN` to send a Bearer authorization header. Supply a bearer token accepted by the API. For this example, append `api.anthropic.com` and `registry.npmjs.org` to `allow`, and put this entry in `credentials`.

```json
{
  "domain": "api.anthropic.com",
  "placeholder": "sbxr-agent-token",
  "environment": "AGENT_BEARER_TOKEN"
}
```

The **physical-host daemon** resolves `AGENT_BEARER_TOKEN` in its own environment when forwarding a matching request. For a foreground daemon, set the variable before starting `sbxr daemon`. A launchd or systemd service uses its service environment. Alternatively, replace `environment` with `keychain_account` and store the token under service `sbxr/dev` with that account in macOS Keychain or Linux Secret Service. [Credential injection](internal/host/egress/proxy.go)

Run the container with the placeholder and mount the guest's **public** CA. The bind source below is a path inside the Ubuntu VM. Node reads `NODE_EXTRA_CA_CERTS` at startup. For curl, use `--cacert /sbxr-ca.crt`. [Guest trust setup](cmd/sbxr-guest/proxy.go)

```sh
docker --context sbxr-dev run --rm -it \
  -v "$PWD:/project:ro" -w /project \
  -v /usr/local/share/ca-certificates/sbxr.crt:/sbxr-ca.crt:ro \
  -e NODE_EXTRA_CA_CERTS=/sbxr-ca.crt \
  -e ANTHROPIC_AUTH_TOKEN=sbxr-agent-token \
  node:24-slim npx --yes @anthropic-ai/claude-code -p 'Describe this project.'
```

## Egress and ports

The daemon resolves only allowed domain names on the physical host. Use a numeric destination for a CIDR-only grant. The guest DNS server returns addresses private to that VM's virtual network. The daemon checks the policy again and pins the upstream dial to a checked IP address. Domain rules match exact names or subdomains such as `*.example.com`. The wildcard excludes the apex. IP rules use CIDR, including `/32` or `/128` for one address. [Policy evaluation](internal/host/egress/config.go)

A matching deny rule takes precedence. HTTP and HTTPS can use a domain grant. Other TCP and UDP flows require an explicit IP grant. Private addresses require an IP grant even when the domain matches. The gateway refuses physical-host interface addresses, loopback and link-local addresses. Traffic outside the supported protocols has no physical-host route. The same policy applies to privileged workloads and Docker image pulls. [Network forwarding](internal/host/egress/flows.go)

HTTPS clients need to trust the host VM's public CA. The proxy replaces an exact `Authorization: Bearer PLACEHOLDER` only for the configured HTTPS destination on port 443. Configure credentials only for upstream services you trust to receive them. A guest can also use the explicit HTTP proxy at port 3128 on the guest's Docker bridge gateway. Use `sbxr host audit dev` to find denied destinations or check injection events. [Proxy](internal/host/egress/proxy.go)

Each host VM has a separate 512-port range for automatic Docker port assignments. Explicit port numbers must be free on the physical host. Check `publish_errors` in `sbxr host list` if a loopback bind fails. Published TCP and UDP ports listen on both physical-host loopback addresses. Inspect the port with `docker --context sbxr-dev port CONTAINER`. When using Testcontainers, point the client at the physical-host socket and tell Ryuk to mount the guest socket. [Testcontainers integration](integration/testcontainers_test.go)

```sh
export DOCKER_HOST="$(docker context inspect sbxr-dev --format '{{.Endpoints.docker.Host}}')"
export TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=/var/run/docker.sock
export TESTCONTAINERS_HOST_OVERRIDE=127.0.0.1
```

## Operate a host VM

```sh
sbxr host stop dev
sbxr host configure dev --cpus 4 --memory 2048 --idle-seconds 600 --share-rw "$PWD"
sbxr host upgrade dev
sbxr host list
```

A new host VM gets two CPUs and 320 MiB on macOS or 384 MiB on Linux. Use `--memory` for workloads that need more RAM. `configure` preserves omitted resource settings. Providing share flags replaces the entire share list. `--clear-shares` removes all shares. `host stop` shuts down Ubuntu. A later Docker connection boots it again. The idle timer tracks Docker streams, published connections and running containers. The OS disk has an 8 GiB cap. The 16 GiB Docker data disk holds images and volumes across explicit OS upgrades. Both disks use ext4 with discard. Status includes allocated disk bytes, worker resident KiB, and a local upgrade indicator. [Lifecycle](internal/host/monitor.go), [disk upgrade](internal/host/upgrade.go)

Audit logs stay in the host's settings directory. To export the host count, pass a full OTLP/HTTP metrics URL to `sbxr daemon --otel-endpoint`, or set `otel_endpoint` in the user-level `sbxr/config.json`. The default makes no telemetry requests. [Telemetry](internal/host/telemetry.go)

## Build and verify

Install mise, a native compiler, Cargo, uv, zstd, jq, and a Docker CLI with a working BuildKit backend. On macOS, install Xcode Command Line Tools. Linux builders need the development tools for upstream libkrun. Runtime users install the bundled libraries. The build pins libkrun 1.19.8 and libkrunfw 5.6.4. Upstream libkrun 1.19.8 loads the ABI 5 firmware library. The bundle uses the Ubuntu kernel. [Runtime build](tasks/runtime-build)

```sh
mise install
mise run ci
mise run guest-build
mise run runtime-build
export PATH="$PWD/bin:$PATH"
sbxr host create check --share-rw "$PWD"
mise run vm-siblings check "$PWD"
mise run vm-test check
mise run measure check
```

Pull requests exercise the Linux amd64 Docker and isolation suites on a GitHub-hosted runner. The job fails if KVM is unavailable. The hardware and release workflow uses dedicated ephemeral runners labeled `sbxr-macos-arm64`, `sbxr-linux-amd64`, and `sbxr-linux-arm64`. Provide a physical Apple Silicon Mac and Linux hosts with user-accessible KVM for the hardware gate. GitHub's hosted Apple Silicon runners do not support nested virtualization. The release waits for all three native jobs. Publishing the Homebrew cask requires `HOMEBREW_TAP_TOKEN` with write access to the tap. [VM workflow](.github/workflows/vm.yml), [GitHub runner limitations](https://docs.github.com/en/actions/reference/runners/github-hosted-runners)

Run the memory check on an otherwise idle physical host. It samples system-wide memory before boot, after Docker is ready, and after shutdown. On macOS it uses page size times wired pages plus nonnegative anonymous-minus-purgeable pages plus pages occupied by the compressor. On Linux it uses `MemTotal - MemAvailable` from `/proc/meminfo`. Each sample is the median of seven readings. The check subtracts the mean of the two stopped samples from the running sample and times the first Docker version call. The target is 384 MiB and the hard limit is 512 MiB. [Measurement task](tasks/measure)

### Engine-only baseline on 2026-11-26

| Machine                                                | Configured guest | System-wide growth      | Cold Docker wake      |
| ------------------------------------------------------ | ---------------- | ----------------------- | --------------------- |
| Physical Apple M4 Pro, macOS 26.7.2                    | 2 CPUs, 320 MiB  | 288.8, 311.9, 289.5 MiB | 3.884, 3.822, 3.824 s |
| Linux arm64 KVM inside a 4 GiB Lima VM on the same Mac | 2 CPUs, 384 MiB  | 316.4 MiB               | 89.809 s              |

Each Mac trial started and ended with the host VM stopped. The Linux figures measure the Lima machine. Native Linux hardware measurements and the three-platform CI run are pending. [Measurement procedure](tasks/measure), [hardware jobs](.github/workflows/vm.yml)

### Sibling runtime verification on 2026-11-27

| Machine                                            | Configured engine | Idle engine growth | Cold Docker wake |
| -------------------------------------------------- | ----------------- | ------------------ | ---------------- |
| Physical Apple M4 Pro, macOS 26.7.2                | 2 CPUs, 320 MiB   | 325.1 MiB          | 3.942 s          |
| Linux arm64 KVM in a 4 GiB Lima VM on the same Mac | 2 CPUs, 384 MiB   | 333.2 MiB          | 86.295 s         |

Both measurements cover the engine with zero running workload VMs. The macOS suite and the Linux checks exercised distinct workload kernels, project mounts, named volumes, credentials, isolation, Compose, image builds, foreign images and Testcontainers with Ryuk. The Linux checks ran in stages on the Lima runner. [Sibling checks](tasks/vm-siblings), [Docker workflows](tasks/vm-test), [measurement procedure](tasks/measure)
