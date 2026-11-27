## Stage 1: local product

### What we want

sbxr is a Go project. Stage 1 is a polished local product. Stage 2 (Kubernetes) comes later.

The main Stage 1 user is a developer who runs AI coding agents and other untrusted code in Docker. Defaults favor safety.

1. A local CLI (`sbxr`) and one per-user daemon on macOS arm64, Linux amd64, and Linux arm64. The daemon runs real Docker Engine inside a named Ubuntu 26.04 LTS libkrun microVM. Docker uses the sbxr containerd shim by default. The shim asks the physical-host daemon to boot one sibling microVM per container. Docker owns images, volumes, networks and container lifecycle. The user reaches the VM through `docker context`.
2. Multiple host VMs: each host VM has a name, its own Docker context, credential authority, and egress policy.
3. Credentials through a MITM (man-in-the-middle) proxy on the physical host, like smolvm (https://github.com/smol-machines/smolvm). Real secret values and private CA keys stay on the physical host. A guest gets only placeholders and the public CA certificate it needs. Stage 1 injects HTTP API tokens (for example `Authorization` headers). Real values come from the OS keychain (macOS Keychain, Linux Secret Service) or from references to environment variables. Document which process resolves environment variable references.
4. Egress control per host VM. The user allows or denies destinations by domain (for example `example.com` and `*.example.com`) and by IP range (for example `203.0.113.0/24`). Rules match domains and IP ranges only, not URL paths. The policy covers all traffic that leaves the host VM, including image pulls by `dockerd`. A new host VM denies all egress except an editable preset: name resolution through sbxr on the physical host, Docker Hub, and common image registries.
5. Low cost when idle: a host VM stops or sleeps after an idle timeout and wakes on the first Docker API connection.
6. Host files: no shares by default. The user adds project directories per host VM, read-only or read-write.
7. Published ports listen only on loopback (`127.0.0.1` and `::1`) of the physical host.
8. Images for a foreign architecture (for example amd64 images on Apple Silicon) run through emulation.
9. Docker workflows that must work: `run`, `exec`, `logs`, `build`, Compose, and Testcontainers.
10. Install through a Homebrew tap on macOS and a tarball on Linux, without `sudo`. Ad-hoc signed macOS binaries are fine for Stage 1.
11. Stage 1 is done when all of these hold:
    - The Docker workflows pass on real VMs in CI on macOS and Linux. If hosted runners cannot run the VMs, say so and propose runners that can. Do not skip the tests.
    - Egress, credential, and isolation tests pass, including bypass attempts by guest root.
    - Memory growth meets the target on real hardware. Wake time is measured and reported.
    - A new user can install sbxr and run a sandboxed agent in minutes by following the docs.

### What we care about

Terms:

- Physical host: the Mac or Linux machine.
- Host VM: the Ubuntu VM that runs `dockerd`. Each host VM has one Docker context.
- Workload VM: a sibling VM running a Docker container.
- Guest: software inside either VM.

Language and dependencies:

- Go only. No Rust in the project.
- Load libkrun with `purego` (https://github.com/ebitengine/purego).
- sbxr builds and bundles one pinned upstream version of libkrun and libkrunfw. Patches are allowed, but keep them as few as possible.
- Use recent versions of all dependencies. Check each dependency against its latest release before you pin it.
- Build only for `darwin/arm64`, `linux/amd64`, and `linux/arm64`.

UX and DevEx:

- Use `cobra` for the CLI and follow https://clig.dev/.
- Clear package boundaries: the physical-host side, the guest side, and the protocol between them are separate. Platform-specific code is isolated.
- Enforce package boundaries with `depguard` rules in `.golangci.yml`. Also ban mock libraries there.
- Repository tasks are discoverable through `mise run`, give fast local feedback, and fail with clear errors.
- sbxr coexists with Docker Desktop, OrbStack, and Colima. It never changes the user's current Docker context unless asked.
- When egress policy blocks a connection, the user sees it quickly and can fix the rule. Agents often need package registries (npm, PyPI, Go proxy) that the preset does not allow.
- Credential injection needs the container to trust the sbxr CA, but container images have their own trust stores. Give the user a clear way to set up this trust, so injection does not fail silently.
- Testcontainers starts a `ryuk` container that mounts `docker.sock`, and tests connect to published ports from the physical host. Both must work.

Operations:

- Each host VM gets small default CPU and memory. The user can change them per host VM. The memory target in Memory applies to measured growth, not to the configured size.
- The host VM disk is sparse, has a size cap, and returns freed space to the physical host. `sbxr` shows disk usage.
- Guest OS updates are explicit (`sbxr host upgrade`). An upgrade keeps images, volumes, and other Docker data. sbxr warns when the installed sbxr release bundles a newer guest OS than a host VM runs. This check is local and makes no network calls.
- Physical host sleep, resume, and network changes need no VM restart. The guest clock resyncs, and DNS and egress keep working.
- Idle stop counts running containers, builds, exec sessions, streams, and open connections on published ports, not only API calls.
- A local audit log records allowed and denied connections and credential injections. The user can query it with `sbxr`. It never contains real secret values.
- No phone-home. OpenTelemetry export runs only when the user sets an endpoint.

Negative space programming:

- Assert invariants that sbxr's own code guarantees. Return errors for anything that crosses a boundary: user input, files, network, the guest, FFI, and time.
- Assertions stay on in release builds.
- A failed assertion crashes the process. Its supervisor restarts it, and the restarted process recovers from disk state.

Process model:

- Run exactly one sbxr daemon per user on the physical host. It owns and supervises everything on the physical host.
- The CLI talks to the daemon over a local unix socket using JSON-RPC 2.0.
- No per-VM launchd or systemd units on the physical host. At most one unit for the daemon itself.

Architecture limits:

- No nested virtualization.
- Real `dockerd` inside the host VM. Do not reimplement the Docker Engine API.
- Use systemd as init in the host VM. Ubuntu's `dockerd` and `containerd` packages ship systemd units, and on cgroup v2 `dockerd` uses the systemd cgroup driver when systemd is available. The sbxr guest agent runs as a systemd service.
- Use the Ubuntu kernel. Use a minimal non-Ubuntu kernel only if measurements show it is needed, and only after the user approves it.

Memory:

- Minimize the memory growth that each running host VM adds. Target 384 MiB, hard limit 512 MiB.
- Measure system-wide used memory growth on the physical host. On macOS, use the htop 3.5.3 Mem-used formula: (wired + max(anonymous - purgeable, 0) + compressor) times page size. No Linux method is chosen yet. Choose one and document it.
- Show per-process resident memory (RES) in `sbxr` status, but do not use it as the gate.
- Use libkrun resource features such as the memory balloon and free page reporting. smolvm is an example that probably does this well.

Security:

- The VM, not the container, is the hard trust boundary.
- A guest never sees real secret values or private CA keys.
- Everything in a host VM shares that host VM's credentials, egress policy, and data. sbxr does not block privileged, `docker.sock`, or Docker-in-Docker workloads. It makes this shared scope clear, so users split trust by using separate host VMs.
- Enforce egress policy on the physical host, not in the guest. Deny traffic that the policy cannot classify, unless the user allows it. Document the precedence between domain and IP rules.
- sbxr reads its own settings only from CLI flags and the user's sbxr config. It never reads sbxr settings from project directories, because untrusted code can write there.

Tests:

- No fakes or mocks. Test against real VMs, real `dockerd`, and real `containerd`.
- Tests must be reliable and fail loudly. An empty test selection or an unexpected skip is a failure.

Earlier findings. Treat them as leads to verify, not facts, because upstream projects change:

- libkrun's implicit vsock let a guest reach `127.0.0.1` on the physical host. Implicit vsock and TSI (libkrun's transparent socket impersonation) may expose similar paths.
- With default settings, gvproxy let one host VM reach ports that another host VM published on host loopback. Two gvproxy instances collided on one loopback port, and libkrun then panicked a vCPU.
- Clones of one booted base image shared `/etc/machine-id`.
- macOS `phys_footprint` over-counted libkrun guest memory, so it looked larger than the real cost.
- Docker failed to create containers with the containerd EROFS snapshotter. A Docker store on a macOS virtiofs share broke image-layer operations. The Docker and containerd stores worked on the VM's ext4 disk.
- Any Docker API user can set Docker labels, so labels could not safely grant credentials.
- Unix socket paths have a length limit (104 bytes on macOS and 108 bytes on Linux, including the trailing NUL). A 104-byte path failed on macOS.
- `net/http` recovers handler panics, so a panic inside a handler did not stop the process.

Repository rules:

- Follow `AGENTS.md`. Run `mise run ci` before you consider a change complete.
- Keep `LICENSE.md`. Copied Apache-2.0 files (for example from nerdbox or smolvm) keep their license headers. Modified copies also get a change notice.

## Stage 2: Kubernetes

### What we want

1. A containerd shim (`containerd-shim-sbxr-v2`) used as a Kubernetes `RuntimeClass` handler.
2. One VM per pod by default (many containers per VM).
3. Adapt mostly the nerdbox design (https://github.com/containerd/nerdbox).

### What we care about

- Do not build Stage 2 until asked. Avoid Stage 1 choices that would block it.
- Stage 1 rules for language, dependencies, UX and DevEx, negative space programming, security, and tests apply. Stage 1 rules about the per-user daemon, the host VM, `dockerd`, systemd, the kernel, and memory targets do not apply to pod VMs automatically.
- Linux nodes only.
- The shim runs standalone on the node. It does not depend on the per-user daemon from Stage 1.
- Reuse the Stage 1 VM layer instead of building a second one.
- Test against real Kubernetes and real `containerd`. No fakes.

Earlier findings. Treat them as leads to verify, not facts:

- When `dockerd` starts a containerd shim, it passes only `spec.Root.Path`, an already mounted overlay inside the VM kernel, not the image layers. Check what containerd passes through CRI before you design rootfs handling.
