# sbxr v2: persistent microVMs from OCI images

Install an OCI image once. Boot it as a named local microVM, work offline, and keep changes across restarts.

The default image runs Ubuntu 26.04 LTS with systemd and Docker. Other native-architecture OCI images compatible with the Linux guest kernel need no modifications, agent, shell, entrypoint, systemd, or Docker.

## Quickstart

```sh
brew install albertsko/tap/sbxr
sbxr doctor
sbxr add dev
sbxr config --cpu 4 --mem 4G
sbxr start
sbxr exec -- cat /etc/os-release
sbxr sh
```

## Technology and platforms

Target macOS 14+ arm64 with Hypervisor.framework and Linux amd64 and arm64 with KVM and glibc 2.35+. The glibc minimum applies to the host, not the guest. Require no host container engine for normal use.

Use Go, `github.com/spf13/cobra`, and the [CLI Guidelines](https://clig.dev/).

Build and bundle a recent stable `libkrun` 1.x and a maintained Linux LTS guest kernel from pinned, verified upstream sources. Use `kernel.org` for Linux. Load the bundled `libkrun` through `github.com/ebitengine/purego`. Require no system-installed `libkrun` or guest kernel.

## Repository Layout

Start with `github.com/albertsko/go-kickstart`. Leave internal protocols and private storage formats open.

```text
cmd/                 Thin entry points for sbxr, sbxr-guest, and sbxr-build
internal/
├── host/
│   ├── cli/         Commands and presentation
│   ├── config/      Settings, validation, and persistence
│   ├── daemon/      Start coordination and login activation
│   ├── vm/          VM ownership and lifecycle
│   ├── image/       Image resolution and installation
│   ├── network/     DNS and traffic policy
│   ├── credential/  Host credential providers
│   └── relay/       Docker and SSH connections
├── guest/           Guest supervision and execution
├── proto/           Shared host and guest contracts
└── build/           Build tooling only
pkg/debug/           Structured logging, diagnostics, and assertions
kernel/              Linux LTS verification, architecture configs, patches, and build recipes
libkrun/             libkrun verification, platform configs, patches, and build recipes
mise.toml            Project-managed dependency pins, checksums, and tools
images/              Maintained OCI images
packaging/           Installation and distribution
scripts/ci/          CI-specific automation
tasks/               Developer tasks
e2e/                 End-to-end verification
docs/                User documentation
.github/workflows/   CI and release pipelines
```

Enforce import boundaries in CI. Host and guest never import each other. `proto` and `pkg/debug` depend on neither. Only `cmd/sbxr-build` may import `internal/build` from outside that tree. Build packages use only that tree and the standard library.

Limit `cmd/` to initializing `pkg/debug`, wiring dependencies, delegating execution, and returning exit status. Use caller-supplied loggers, consistent fields, and secret redaction. Assert only internal invariants. Return actionable errors for external failures.

## CLI Layout

Prefix commands with `sbxr`. Brackets mark optional arguments, `|` alternatives, and `...` repetition.

```text
--help | -h | help [COMMAND] | --version | -v
doctor [--json]
status [NAME] [--json]
ls [--json]
add NAME [SOURCE] [--cpu N] [--mem SIZE] [--disk SIZE]
use NAME
config [NAME] [--apply | SETTINGS ...] [--json]
start [NAME] [--ssh-agent]
stop [NAME] [--force]
rm NAME
exec [NAME] -- COMMAND [ARG ...]
sh [NAME]
logs [NAME] [-f | --follow]
export [NAME] FILE
import FILE NEW_NAME
cred add [NAME] --host HOST PROVIDER [--header FIELD] [--template VALUE]
cred ls [NAME] [--json]
cred rm [NAME] HOST
```

For `[NAME]`, prefer an explicit name, then the selection saved by `use NAME`, then the sole installed VM. Never save an implicit choice. An explicit name overrides the selection for one command. If a specified or saved VM is missing, fail rather than choosing another.

`use` selects an existing VM without starting or stopping it. Mark the default in `ls`. With no selection, suggest `add` for zero VMs or `use NAME` for several. A lone argument to `export` or `cred rm` is the file or host. `rm NAME` always requires a name and clears a matching selection.

- `ls` summarizes all VMs. `status` details one VM's image, resources, VM and workload states, autostart, and relay availability.
- `doctor` reports daemon state, reachability, PID, and versions. Check virtualization, bundled tools, endpoints, permissions, configuration drift, login registration, and DNS. Inspect owners independently. Bound checks, explain failures, suggest fixes, and return failure if any check fails.
- `status`, `ls`, and `doctor` never start the daemon or change settings. An idle runtime with no daemon is healthy.
- Provide help, examples, actionable errors, and noninteractive management. Send results to stdout and diagnostics to stderr. Default to plain text. Emit JSON lists as arrays.
- Exit `0` on success, `1` on input or operational errors, and `70` on internal assertions. `exec` and `sh` pass through guest exit codes.

## Config Layout

Use one editable YAML file per VM. Respect `XDG_CONFIG_HOME`, `XDG_STATE_HOME`, and `XDG_CACHE_HOME`. Default paths:

```text
~/.config/sbxr/vms/dev.yaml       Desired settings for dev
~/.local/state/sbxr/current        Selected VM
~/.local/state/sbxr/vms/dev/      Disk, metadata, logs, applied settings, and local approvals
~/.cache/sbxr/images/             Disposable image cache
```

Defaults for `sbxr add dev`:

```yaml
version: 1
cpu: 2
mem: 2GiB
autostart: false
dns: auto
egress: hostnames
private_domains: []
allowed_domains: []
publish: []
docker: true
credentials: []
```

Example: a development VM with restricted egress, private DNS, and a locally approved GitHub credential provider:

```yaml
version: 1
cpu: 8
mem: 16GiB
autostart: true
dns: auto
egress: allowlist
private_domains: [internal.example.com]
allowed_domains: [api.github.com, packages.internal.example.com, registry.npmjs.org]
publish: ["127.0.0.1:8080:80/tcp", "127.0.0.1:5353:53/udp"]
docker: true
credentials:
  - host: api.github.com
    command: [/usr/local/bin/gh, auth, token]
```

Use [`go.yaml.in/yaml/v4`](https://pkg.go.dev/go.yaml.in/yaml/v4). Write the field order above with two-space indentation. Sort unordered collections, preserve meaningful sequence order, and produce identical output for unchanged settings. Reject unknown fields, duplicate keys, unsupported versions, and multiple documents.

The filename identifies an installed VM. YAML alone never creates one. Keep the name, source, digest, architecture, OCI process settings, and disk capacity (default `64GiB`) fixed at creation. Default `docker` to false for an explicit source.

`config` shows applied settings and reports pending edits. Edit only stopped VMs. CLI edits apply immediately. Reject conflicting edits rather than overwriting pending YAML. Use `config --apply` to validate hand edits and reconcile login registration. Commit changes atomically or retain the previous applied settings. Runtime changes take effect next boot. Never run providers from unapplied YAML.

`SETTINGS` includes `--cpu`, `--mem`, `--autostart`, `--dns`, `--egress`, `--docker`, and the list flags below. Manage credentials through `cred`.

Use the VM name as its hostname. Allow 1-63 lowercase ASCII letters, digits, or internal hyphens. Require positive whole CPU counts and resource sizes within platform limits. Memory and disk accept `M`, `G`, `MiB`, or `GiB` case-insensitively. Require units. Write and display whole `GiB` where possible, otherwise `MiB` (`1024M` → `1GiB`, `1536M` → `1536MiB`).

Bare boolean flags enable a setting. Append `=false` to disable it. Repeat `--private-domain SUFFIX`, `--allow-domain HOST`, or `-p SPEC` (`--publish SPEC`) to replace a list. Clear with `--clear-private-domains`, `--clear-allowed-domains`, or `--clear-ports`. Reject setting and clearing the same list. SSH forwarding is a start option, never a saved setting.

## Architecture

```text
Host user
├── CLI ─────────────── selects VMs and contacts running owners directly
├── On-demand daemon ── coordinates starts and discovers running VMs
└── Owner per VM ────── controls the disk, sessions, network, optional relays and boot CA
    └── MicroVM ─────── isolation and policy boundary
        ├── Guest supervisor ── stays available for repair
        └── OCI workload ────── application, systemd services, or no process
```

Keep configuration, state, caches, and live endpoints separate and private to the host user.

Treat images, archives, and guest traffic as untrusted. Enforce resources and networking on the host. Authenticate control traffic for each boot. Never expose host management sockets, arbitrary host paths, or signing keys to guests.

Allow only one disk writer. Block conflicting operations, including during recovery. Owner death must end the VM before another writer takes over. Never infer ownership from a missing socket or signal a process solely by saved PID.

## Image sources

Choose at most one `SOURCE` for `add`. The default is `ghcr.io/albertsko/sbxr-docker:latest`.

- `--image REF`: HTTPS registry → local Docker → local Podman. Use the first match, not the newest timestamp. Continue only for a missing image or uninstalled optional engine. Stop on authentication, permission, connection, platform, missing layer, or integrity errors.
- `--from-registry REF`, `--from-docker REF`, or `--from-podman REF`: use only the named source.
- `--archive FILE`: read an OCI image archive or Docker save stream. Use `-` for stdin.

Read local images directly from the engine without pulling or creating an intermediate archive. Explicit local sources never contact a registry. Report the chosen source and immutable image identity.

Install one verified, compatible image into an independent writable disk. Preserve OCI filesystem and process semantics. Bound resource use, isolate extraction, and never run the workload during installation. Reject unsafe, incomplete, or ambiguous images without exposing partial VMs or replacing existing ones.

Leave the VM stopped. Boot without a registry, tag lookup, or cache. `rm` deletes only a stopped VM and its data, never source images or external credentials.

## Lifecycle

Start one per-user daemon on the first request to boot a VM. Concurrent starts share it. Reject duplicate starts. Exit after the last VM stops and no starts are pending. Serialize exit against new starts. Never require manual installation, wake VMs implicitly, or stop idle VMs.

Register login activation through launchd on macOS or the systemd user manager on Linux when the first VM enables autostart. Unregister when the last disables it or is removed. Never change Linux linger or start or stop VMs during registration. On failure report the error and keep the previous settings.

- **Login:** At user-manager startup, start enabled stopped VMs with bounded concurrency. Skip running VMs and isolate failures. Do not retry failed workloads.
- **Manual start:** Start only the requested VM. Never change its saved configuration.
- **Crash:** Recover the daemon automatically while VMs remain. Rediscover owners without interrupting sessions, ports, or boot CAs. Never restart intentionally stopped VMs.
- **Upgrade:** Coordinate a single replacement of a reachable older daemon when both versions are full semantic versions. Drain pending starts. Keep old owners controllable until next VM boot. Do not replay login activation.
- **Shutdown:** When the user manager ends, reject new starts, account for pending starts, and stop VMs concurrently. Shut down services gracefully and sync storage. Force only on timeout or `--force`. Log failures and recover storage after unclean stops.

Without the daemon, use owners for live status, stop, exec, shell, and enabled Docker access. Logs, configuration, export, and import work locally.

## Guest and execution

Honor OCI entrypoint, arguments, environment, user, working directory, and stop signal. Support systemd service management, delegated cgroup v2, volatile `/run`, and graceful shutdown without compromising guest recovery.

- Boot failure releases resources. Workload launch failure fails `start` but leaves the VM available for repair as guest root in `/`. A missing command or later workload exit also leaves the VM available.
- `exec` supports concurrent commands, exact arguments, stdin, separate nonterminal stdout and stderr, signals, terminal resize, and exit status. Disconnect ends only that command group.
- `sh` opens an interactive guest shell. A missing shell must not prevent direct `exec`.
- `logs` reads the current or last boot's console from the beginning. Reset on boot. Follow mode survives truncation and replacement until interrupted.

## Networking

Mediate DNS, TCP, and UDP on the host for each VM, including nested containers. Configure egress separately from DNS.

- `hostnames` (default) allows DNS queries and requires a live per-VM DNS grant for outbound connections.
- `allowlist` grants access the same way but forwards only queries for exact names in `allowed_domains`. An empty list denies all external queries and grants. `private_domains` selects a resolver, not permission to connect.
- `all` permits direct IP connections.
- `none` blocks outbound traffic including external DNS. Keep guest management and replies to published connections.

For an authorized query, follow valid CNAME aliases without granting independent permission to query the aliases. Grant only terminal A or AAAA addresses from complete successful answers. Reject loops and conflicting aliases. Ignore unrelated records. Expire grants at the shortest remaining TTL in the chain, including the address. Never reuse a zero-TTL grant.

Grants authorize IPs, not services. A literal IP or another hostname sharing that IP remains reachable during the grant. Always exclude loopback, unspecified, link-local, VM gateway, and cloud metadata destinations.

Choose the DNS route before sending a query. Use host DNS for configured private suffixes in every mode. Prefer the longest split-domain match and invalidate obsolete grants when routes change.

```text
auto (default)
  private, local, split, search, or VPN default route → host DNS
  public name → Cloudflare Security DoH → Quad9 Secure DoH on transport outage only
host          → host DNS
cloudflare    → Cloudflare Security DoH only
quad9         → Quad9 Secure DoH only
```

Local names include single labels and suffixes `local`, `home.arpa`, `internal`, and `lan`. If route discovery fails, `auto` uses host DNS with a warning. Never retry a negative answer, policy block, or validation failure through another resolver. Never silently downgrade public DNS over HTTPS (DoH) to host DNS.

Publish `[address:]host-port:guest-port[/tcp|udp]` through `config`. Default to `127.0.0.1` and TCP. Reject conflicts. On binding failure, fail boot and release partial listeners. Release listeners on stop. Preserve TCP replies after clients finish writing, keep UDP clients separate, and support ports published by nested containers.

## HTTPS credentials

Grants apply to the whole VM and default to none. Bind an exact lowercase host to one provider. Default to `Authorization: Bearer {secret}`. Store only references. Keep secrets and private keys on the host and out of logs. A trusted destination can disclose credentials it receives.

```sh
sbxr cred add dev --host api.example.com --env API_TOKEN
sbxr cred add dev --host api.github.com --command "gh auth token"
```

`--env` captures the manual start caller's variable for one boot. Reject missing values and combinations with autostart. `--command` accepts a single string with quoted arguments and escapes. Resolve the executable at approval, store the absolute path and arguments, and run directly without shell expansion, prompts, or guest input.

`cred add` authorizes the VM, destination, provider, arguments, header, and template locally. YAML cannot confer authority. Reject unapproved changes on `config --apply`.

Inject only over HTTPS on TCP port `443`. Verify the approved name, live DNS grant, HTTP destination, and upstream certificate against host trust on every request, including redirects and reused connections. Refresh command credentials per request. Fail closed without stale values. Provide fresh public CA trust for one boot. Nested containers opt in explicitly.

## Optional relays

The VM owner maintains both relays across daemon replacement and closes them on VM stop. Relay failures do not affect VM health.

Follow [Docker's Ubuntu installation guide](https://docs.docker.com/engine/install/ubuntu/) for the default image. Include `docker-ce`, `docker-ce-cli`, `containerd.io`, `docker-buildx-plugin`, and `docker-compose-plugin`. Manage Docker and containerd with systemd. Persist images, containers, and volumes.

`config --docker` enables the relay for any image. `--docker=false` disables the relay, not the service. `config --json` returns `docker_host` as a private `unix://` URI or `null` when disabled. Use it with `DOCKER_HOST` or `docker --host`. Never change host contexts. Bind mounts refer to guest paths.

Relay traffic to the guest Unix socket. Support streaming builds, interactive and upgraded connections, and responses after input EOF. Never wait for Docker during boot, wake a stopped VM, or queue requests for an unavailable service.

`start --ssh-agent` forwards the caller's `SSH_AUTH_SOCK` for that boot only. Reject an unusable agent before boot. Guest processes can request signatures subject to agent policy, but never receive private keys. If the agent disappears, fail requests without switching agents. Never enable forwarding automatically on login, reboot, or import.

## Offline VM backups

```text
Stopped VM → sbxr export dev backup.tar.zst → sbxr import backup.tar.zst restored → Stopped copy
```

Transfer the installed VM offline under exclusive disk ownership. Preserve the sparse disk and applied settings. Verify compatibility and integrity before restoring. Never boot on import, overwrite destinations, expose partial results, or change the selection.

Exclude host secrets, logs, and runtime state. Disable autostart and SSH forwarding on import. Strip credential grants without invoking providers and report dropped hosts. Guest data may still be sensitive.

## Distribution and release pipelines

```text
kernel       kernel/ → verify upstream source → build and test per guest architecture → publish
libkrun      libkrun/ → verify upstream source → build and test per host platform → publish
sbxr         Verified component releases + CLI + guest tools → assemble → test → approve → publish → Homebrew
sbxr-docker  Weekly amd64 + arm64 build → inventory packages → test by digest → promote to latest
```

**Kernel and libkrun.** Release independently under `kernel-v*` and `libkrun-v*` tags. Include the upstream version and an sbxr revision, for example `kernel-v6.18.65-sbxr.1`. Bump the revision when patches, configuration, or recipes change without an upstream version change. Never replace published artifacts.

**Host.** Release `sbxr` under `v*` tags. Only host releases qualify as GitHub's latest release. Verify each component against its pinned checksum and bundle it without rebuilding. Include everything needed for offline boot. Sign macOS binaries with virtualization entitlements. Test archives, tap installs, and upgrades on all three platforms. Publish the exact candidates tested.

**Default image.** Build `sbxr-docker` weekly or on demand from `ubuntu:26.04` and current Ubuntu and Docker packages. Do not pin the base digest or package versions or use Ubuntu snapshots. Inventory the resulting packages and promote only the tested digest to `latest`. Host releases record that digest without rebuilding or promoting the image.

Protect publishing credentials and writable caches from untrusted builds. Publish checksums, licenses, matching sources, revisions, configurations, patches, and recipes. Prevent Homebrew downgrades, retain historical artifacts, and honor source offers for at least three years.

## Dependency updates

Keep all project-managed versions, revisions, source hashes, and per-target artifact checksums in `mise.toml` under `[env]`. Reference tool versions from `[tools]`. Disable the mise lockfile with `lockfile = false` under `[settings]`.

Run three independent update pipelines weekly and on demand. Each opens a focused PR:

- **Kernel:** Update the upstream version and source checksum together. Verify provenance and test both guest architectures.
- **libkrun:** Update the upstream version and commit together. Verify patches and test all host targets.
- **Mise tools:** Update version variables without rewriting the `[tools]` templates.

Keep upstream source pins separate from the component releases used by `sbxr`. After publishing a component, open a separate PR to update its release identity and artifact checksums together. Until that PR merges, host builds use the previous verified release.

Use Dependabot for Go modules and GitHub Actions. Keep Go dependencies in `go.mod` and `go.sum`, and pin third-party actions to full commit SHAs in workflow files.

## Scope

Kubernetes guests and disposable GitHub Actions job VMs are future uses, not dependencies or commands. Legacy migration, cross-architecture emulation, live migration, snapshots, and remote control are out of scope.

## Engineering principles

- Keep GitHub Actions declarative. Call actions, mise tasks, or scripts in `scripts/ci/` instead of embedding shell logic in workflows. Prefer existing tools over custom wrappers. Use Go when Bash would require complex workarounds.
- Write idiomatic Go 1.27. Keep Bash flat and procedural, with guard clauses and a clear happy path. Prefer direct solutions and short names such as `e2e / vm`.
- Use focused unit tests for logic and edge cases. Prefer real integrations over mocks. Fuzz only during development and turn failures into deterministic regression tests.
- Run `vm`, `network`, `docker`, `daemon`, `credentials`, and `backup` suites independently and in parallel. Isolate disposable state and clean up reliably. Cover failures, recovery, upgrades, and cross-VM isolation.
- Target five minutes per GitHub Actions workflow. Measure elapsed time, parallelize independent work, and reuse verified artifacts. Justify exceptions for cold builds rather than cutting coverage.
- Before promotion, verify Linux binaries and native dependencies require no glibc symbols newer than 2.35. Test standalone packages on glibc 2.35 without Homebrew libraries on both architectures.
- On all three targets, load bundled `libkrun` via `purego` from the packaged CLI, create and release a virtualization context, and boot a real hardware-backed VM. Record OS, architecture, build, and results. Skips are not boot evidence.
