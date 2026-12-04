# Known bugs

Open bugs in `v0.1.3`, found during the `v0.1.3` release and the showcase on macOS arm64. Each entry gives a workaround when one exists.

## Daemon and service

- **The user service keeps the old keg path after `brew upgrade`.** The launchd unit stores the resolved, versioned path of the `sbxr` executable (`internal/local/unit/unit.go:61`). After `brew upgrade` and cleanup, the unit points at a removed keg. Workaround: run `sbxr init` after every upgrade.
- **An auto-started daemon can lock out the launchd service.** When the CLI cannot reach the daemon, it starts one itself (`internal/local/cli/client.go:130-145`, `startDaemon`). If that happens while the launchd service is down, the CLI-started daemon holds the lock. launchd then restarts its own daemon again and again, and each try exits with `another sbxr daemon is already running` (exit code 70). Check with `launchctl print gui/$(id -u)/dev.sbxr.daemon`: a growing `runs` count and `last exit code = 70`. Workaround: stop the daemon whose command is `/opt/homebrew/bin/sbxr __daemon` (not the Cellar path) while no host VM runs. launchd then starts its own daemon.
- **`sbxr host upgrade` does not exist.** `PROMPT.md` describes an explicit root image update command, but the CLI has none. An existing host VM uses the installed root image at its next start (`internal/local/daemon/host.go`). The `v0.1.3` tag message names this command by mistake. [Decision 0015](decisions/0015-v0.1.3-showcase-fixes-and-waivers.md) records the correction.

## Egress and credentials

- **Every credential-injected HTTP/2 request logs a false denial.** The request succeeds and the server receives the configured header, but `sbxr egress denied` shows one `credential` event with `proto: h2` and `reason: invalid_request` for each request. These events add noise to the denial list. The cause is not known yet.

## Tests and measurements

- **The memory gate counts other processes.** The gate metric uses system-wide counters (`e2e/stage5_measure_test.go`). When other processes decompress pages during the measurement window, measured growth goes up. On a Mac with heavy memory pressure, the `v0.1.3` median was 591.88 MiB. An estimate without that effect gives about 505 MiB, in line with `v0.1.1` and `v0.1.2`. Run the gate with other VMs stopped.
- **The release quickstart fails intermittently at the preview step.** The failure `incorrect or mutating preview` appeared in runs 46484606818 and 47294034447. The cause is not known yet. The release workflow now uploads a sanitized failure log to capture the next occurrence.
- **A build test failed once with a DNS timeout.** `TestE2E/docker_workflows/buildkit_ca_secret/docker-container` failed once on `f29ed05` while the VM suite ran at the same time. curl inside the builder could not resolve a test name within 5 seconds. The rerun passed.
