# CLI reference

Command results go to stdout. Diagnostics go to stderr. Commands use plain text and do not prompt. See [Lifecycle operation](lifecycle.md) for native service setup, login, shutdown, logs, and upgrades.

## Setup and diagnostics

```sh
sbxr --version
sbxr daemon install
sbxr daemon status --json
sbxr daemon uninstall
sbxr doctor --json
```

`daemon install` installs and starts a per-user launchd agent or systemd unit. `daemon uninstall` stops VMs and removes the unit. `daemon status` reports native unit state, PID, daemon reachability, and daemon and CLI versions. Omit `--json` for plain text.

Doctor checks virtualization, payload and guest tools, native unit, runtime/socket permissions and lengths, daemon/CLI versions, VM-host versions, and DNS state. Failed checks include a reason and a fix. Doctor runs independent checks concurrently with a 20-second deadline. It reads VM hosts directly, so an incompatible daemon does not hide their results. DNS reports the default route separately from split domains and the public DoH probe. Like other commands, doctor runs the daemon upgrade check first. A failed upgrade check appears on stderr unless the doctor report already includes the same error. See [`cmd/sbxr/doctor.go`](../cmd/sbxr/doctor.go).

## VM commands

```sh
sbxr vm create NAME --image IMAGE --cpus 2 --memory-mib 2048 --disk-gib 64
sbxr vm start NAME
sbxr vm start NAME --publish 127.0.0.1:8080:80
sbxr vm stop NAME
sbxr vm stop NAME --force
sbxr vm rm NAME
sbxr vm ls --json
sbxr vm autostart NAME on
sbxr vm autostart NAME off
sbxr vm exec NAME -- COMMAND ARG...
sbxr vm shell NAME
sbxr vm logs NAME
sbxr vm logs NAME -f
```

VM definitions and installed disks persist between starts. Create defaults to autostart off. `--autostart` enables it at creation. Autostart edits require a stopped VM. Start requires a daemon. Stop and exec also work directly against an existing VM host when the daemon is absent. Exec returns the guest exit code. Logs work offline, and follow continues across VM boots. See [`cmd/sbxr/create.go`](../cmd/sbxr/create.go), [`cmd/sbxr/lifecycle.go`](../cmd/sbxr/lifecycle.go), and [Lifecycle operation](lifecycle.md).

## Docker environment

```sh
eval "$(sbxr env NAME)"
docker info
```

`env NAME` prints a shell-quoted `export DOCKER_HOST=unix://...` line. It reads the saved VM definition without contacting the daemon. A Docker request does not start a stopped VM. See [`cmd/sbxr/env.go`](../cmd/sbxr/env.go).

## Secrets and credential rules

```sh
printf '%s' 'synthetic-value' | sbxr secret set NAME
sbxr secret ls
sbxr secret rm NAME
sbxr vm cred add VM --host example.com --secret NAME
sbxr vm cred ls VM --json
sbxr vm cred rm VM example.com
```

Secrets stay on the physical host. Credential rules belong to a stopped VM's definition and take effect at boot. See [Credentials and container trust](credentials.md) and [`cmd/sbxr/credential.go`](../cmd/sbxr/credential.go).

See [Exit codes](exit-codes.md) for command failure conventions. Use each command's `--help` for supported flags.
