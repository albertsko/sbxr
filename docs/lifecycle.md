# Daemon and VM lifecycle

The per-user daemon accepts VM starts and starts saved autostart VMs at login. Each running VM has an independent `__vm-host` process that owns the disk lock, VM child, network, Docker relay, shell streams, and boot CA. See [`internal/local/daemon`](../internal/local/daemon) and [`internal/local/vmrun`](../internal/local/vmrun).

## Install and inspect

```sh
sbxr daemon install
sbxr daemon status
sbxr daemon status --json
sbxr doctor
sbxr doctor --json
```

Installation creates `~/Library/LaunchAgents/dev.sbxr.daemon.plist` in the GUI login domain on macOS, or `$XDG_CONFIG_HOME/systemd/user/sbxr.service` (`~/.config/systemd/user/sbxr.service` by default) on Linux. Installation starts the unit. It requires a reachable native user manager. Linux also requires `XDG_RUNTIME_DIR`. See [`internal/local/unit`](../internal/local/unit).

`daemon status` reports installed, loaded, and running native unit state, native PID, daemon reachability, and CLI and daemon versions. `doctor` checks virtualization, presence of the kernel, initramfs and libkrun payload files, user unit, socket path lengths, daemon version, VM-host versions, and DNS diagnostics. Failed checks include a reason and a suggested fix. Doctor does not change settings or restart VMs. See [`cmd/sbxr/doctor.go`](../cmd/sbxr/doctor.go).

To stop the unit and its VMs and remove the unit file:

```sh
sbxr daemon uninstall
```

On Linux, doctor reports linger state and suggests `loginctl enable-linger` when linger is off or unavailable. With linger enabled, the user manager and VMs stay alive after logout. sbxr does not change linger policy. There is no pre-login service.

## Login and saved autostart

```sh
sbxr vm create example --image docker.io/library/alpine:latest
sbxr vm autostart example on
sbxr vm autostart example off
sbxr vm ls --json
```

Autostart defaults to off. Change autostart only while the VM is stopped. At daemon startup, enabled stopped VMs start concurrently with a bounded worker count. A corrupt definition or a failed workload does not block healthy siblings. Autostart does not retry failed workloads. A VM already running is left running. See [`internal/local/daemon/lifecycle.go`](../internal/local/daemon/lifecycle.go).

A stopped VM stays stopped until an explicit start or a later login with autostart enabled. There is no idle stop, automatic wake, or policy reload. Configuration changes take effect at the next VM start.

## Commands while the daemon is absent

```sh
sbxr vm exec example -- /bin/sh -c 'exit 7'
sbxr vm shell example
sbxr vm stop example
sbxr vm stop example --force
sbxr vm logs example
sbxr vm logs example -f
eval "$(sbxr env example)"
docker info
```

Exec, shell, stop, and live status connect directly to the owning VM host if the daemon is unavailable. Exec preserves the guest exit code. Logs and env read local files and do not need a daemon. `vm start` requires the installed daemon and reports how to install it if unavailable. Docker connects to the VM host directly. It does not wake a stopped VM. See [`cmd/sbxr/daemon_client.go`](../cmd/sbxr/daemon_client.go) and [`cmd/sbxr/env.go`](../cmd/sbxr/env.go).

`env NAME` prints a shell-quoted `export DOCKER_HOST=unix://...` line for the VM relay. The line supports spaces and apostrophes in paths. Evaluate it in the shell that will run Docker. sbxr does not select a Docker context.

Logs start at byte zero. A new VM boot truncates the console log. Follow mode polls every 200 ms and follows truncation, replacement, or changes in the last up to 64 printed bytes across boots. If a log regrows to at least the old offset between polls and those bytes match, output before that offset can be missed. Follow until interrupted. See [`cmd/sbxr/logs.go`](../cmd/sbxr/logs.go).

## Crash, upgrade, restart, and logout

A daemon crash leaves VM hosts, existing shell and Docker streams, published ports, and boot CAs alive. The native manager restarts a failed daemon. The new daemon discovers existing VM hosts from their control sockets.

An ordinary CLI command replaces a reachable daemon only when both CLI and daemon versions are full semantic versions and the daemon is older. An optional `v` prefix is accepted. Development, invalid, and abbreviated versions do not trigger detach. Two concurrent CLIs coordinate replacement. A stale socket does not authorize a destructive unit restart. The unit keeps the unresolved executable path so an atomic package-manager symlink replacement selects the new executable. See [`internal/local/daemon/upgrade.go`](../internal/local/daemon/upgrade.go).

Upgrade detach drains admitted starts and exits without stopping VM hosts. A VM host keeps its original executable version until that VM stops. New CLIs can stop and exec against old hosts. The guest CA remains unchanged across daemon replacement and changes when the VM stops and starts.

An intentional native restart, uninstall, or logout that terminates the user manager delivers SIGTERM to the daemon and shuts down its VMs. This differs from upgrade detach. The daemon closes start admission before freezing the stop set. It delivers graceful guest stops concurrently, allows 25 seconds for graceful shutdown, then uses a bounded force fallback within its 28-second shutdown budget. The native unit has a 30-second stop timeout. Failures appear in `daemon.log` as `graceful VM stop failed`, `forcing VM stop`, `incomplete VM shutdown`, or `daemon shutdown deadline exceeded`. A forced stop can require filesystem recovery at the next boot. See [`internal/local/daemon/lifecycle.go`](../internal/local/daemon/lifecycle.go).

Killing a VM host terminates its native VM child and releases disk ownership. This is a crash, so disk recovery may be necessary. Never kill a process using only a stale numeric PID.

## Manual evidence still required

The daemon e2e shard uses disposable native jobs, private HOME/XDG directories, and signed versioned binaries. It simulates logout/login using bootout/bootstrap on macOS and stop/start on Linux. Its atomic symlink replacement simulates package installation. These tests do not prove actual desktop logout or an actual package-manager upgrade.

Run the following checks on a disposable development profile and record OS, architecture, build SHA, command output, and observations:

1. Create two VMs, enable autostart on one, and start both. Write a file on each VM's persistent filesystem. Log out of the desktop and log back in. Confirm only the enabled VM starts, both files remain, and the next boot logs show no ext4 recovery.
2. Start a long shell command and a Docker build with an observable guest barrier. Record VM-host/child identities, guest public CA, and a published-port response. Upgrade the installed package through the real package manager. Run `sbxr vm ls` with the new CLI, release the barriers, and verify exact stream/build output, unchanged identities and CA, and port continuity. Stop and exec with the new CLI against the old host.
3. Stop and start the VM. Confirm the guest public CA changes. Record the new VM-host version.

Actual desktop logout and actual package-manager upgrade evidence remain pending until these checks are recorded. Linux KVM CI evidence must name its actual architecture. An amd64 job is not evidence for Linux arm64 boots.
