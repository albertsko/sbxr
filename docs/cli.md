# CLI reference

`sbxr` manages per-user Docker host VMs. Command data is written to stdout. Errors, prompts, progress, and logs are written to stderr.

## Global flags

- `--json`: Write command data as JSON. JSON mode never prompts or writes ANSI styling.
- `--yes`, `-y`: Confirm destructive actions without a prompt.
- `--version`, `-v`: Print the version.
- `--help`, `-h`: Show help.

Prompts appear only when stdin and stderr are terminals, `CI` is unset, and neither `--json` nor `--yes` is set. Otherwise, a command that needs confirmation fails with exit code 64 and names `--yes`.

## Setup and diagnostics

### `sbxr init`

Checks physical-host requirements, creates the configuration directory and initial `config.yaml`, and installs the daemon user unit.

### `sbxr doctor`

Reports:

- Linux `/dev/kvm` read and write access.
- The `com.apple.security.hypervisor` entitlement of the running binary on macOS.
- The Unix socket path length.
- Conflicting `sbxr-*` Docker contexts found by reading the Docker CLI configuration.

Doctor reports failed checks as data. It does not change the machine.

### `sbxr doctor --container <id> [--host <name>]`

Shows the public trust generation, variables injected by the Docker proxy, and variables preserved because the request or image already set them. It never prints variable values.

## Host VM commands

Commands that act on one host VM accept either a positional name or `--host <name>`. If neither is set, they read `default_host` from `config.yaml`.

### `sbxr host create <name>`

Creates a host VM and its `sbxr-<name>` Docker context. The first host becomes `default_host`.

If a valid `hosts/<name>.yaml` exists without persisted VM state, the command preserves and uses that file. This supports first-boot settings such as `registry_mirrors` and `egress.allow`.

### `sbxr host list`

Lists host VM state, config status, published ports, and resident VM process memory.

### `sbxr host status [name] [--host <name>]`

Shows one host VM's state, config status, published ports, resident VM process memory, and CA lifecycle fields. CA fields include the active and desired stores, public and guest-published generations, fingerprint, phase, reason, and fix.

### `sbxr host start [name] [--host <name>]`

Starts one host VM.

### `sbxr host stop [name] [--host <name>]`

Stops one host VM.

### `sbxr host remove [name] [--host <name>] [--yes]`

Stops and permanently removes one host VM, including its Docker context, data disk, CA, and state.

### `sbxr host use <name>`

Sets `default_host`. This command never changes Docker's current context.

### `sbxr host shell [name] [--host <name>]`

Opens a raw debug shell stream in the guest. `--json` is not supported for the raw stream.

## Docker environment

### `sbxr env [name] [--host <name>]`

Prints:

```sh
export DOCKER_CONTEXT=sbxr-<name>
```

## Egress commands

Egress commands use `--host <name>` or `default_host` from `config.yaml`. Rules may be exact domains, wildcard domains such as `*.example.com`, IP addresses, or CIDR prefixes.

### `sbxr egress list [--host <name>]`

Lists the effective allow and deny rules, policy generation, and source of each rule.

### `sbxr egress allow <rule> [--host <name>] [--dry-run]`

Adds an allow rule to the host file. `--dry-run` returns the canonical config diff without writing.

`sbxr egress allow --last` proposes and adds the narrowest rule for the last denied flow. It uses the verified name when available and otherwise uses the exact IP address. It refuses fixed denies, a closed config, and unclassified denials without a bound name.

### `sbxr egress deny <rule> [--host <name>] [--dry-run]`

Adds a deny rule to the host file. Deny rules take precedence over allow rules.

### `sbxr egress remove <rule> [--host <name>] [--dry-run]`

Removes a rule from the host file.

### `sbxr egress denied [--host <name>] [--follow]`

Shows denied audit events. Use `--kind`, `--proto`, or `--reason` to filter events, `--cursor` to continue after an audit ID, and `--limit` to bound historical results.

`--follow` prints historical and new events as NDJSON, one event per line. This stream format applies with or without `--json`.

Credential safety failures appear in this audit stream. `egress allow --last` refuses them because an allow rule cannot bypass credential protocol, source, authority, generation, or CA health checks.

## Credential commands

Credential commands use `--host <name>` or `default_host`.

### `sbxr cred add <name> [--host <name>] [--source <kind>] [--dry-run]`

Adds one credential reference. Required rule flags are `--domain`, `--header`, and `--template`. Select exactly one source:

- Keychain: `--source keychain --keychain <absolute-path> --keychain-service <service> --keychain-account <account>` on macOS. Linux Secret Service uses the service and account without `--keychain`.
- Command: repeat `--command-arg <value>` for each argv element and optionally set `--command-timeout`.
- File: `--file <path>`.

Use `--ttl <duration>`. `0` disables caching, and an omitted TTL uses the default. Command executable, file, and macOS keychain paths are stored as absolute physical-host paths.

On macOS, the command shows the installed pinned helper path and the no-UI notice before reporting verification. It saves only the reference, then verifies through the daemon without using the cache. A failed verification says `Saved, not verified` and includes one static safe reason.

### `sbxr cred list [--host <name>]`

Lists nonsecret rule and source metadata without resolving any source.

### `sbxr cred remove <name> [--host <name>] [--dry-run]`

Removes one host-file credential rule.

### `sbxr cred test <name> [--host <name>]`

Resolves the source in the daemon without reading or filling the cache. Output contains success, the source kind, the header name, and the rendered header value with the secret replaced by `<secret>`. Keychain failures use static reasons such as `locked`, `approval_required`, `helper_integrity`, `protocol_mismatch`, `launch_failure`, `missing`, `timeout`, and `unavailable`.

See [Credentials and container trust](credentials.md) for protocol limits, safe source setup, and build examples.

## CA commands

### `sbxr ca rotate [host] [--host <name>]`

Stages a new CA generation, closes stale intercepted work, publishes the public generation when the guest is running, and lists containers whose processes need restart. A stopped host remains pending until its next start.

### `sbxr ca export [host] [--host <name>] --output <path>`

Atomically writes the pinned Mozilla roots plus that host VM's public CA. The output is public and intended for transient BuildKit secrets outside the build context.

## Configuration commands

Read-only configuration commands work without the daemon. Commands that write configuration call the daemon's validated `Config.Write` method.

Registry mirrors accept HTTPS URLs. Stage 2 also accepts HTTP URLs with a non-loopback IP literal and an explicit nonzero port. HTTP hostname, loopback, unspecified-address, and credential-bearing URLs are rejected. An HTTP mirror is configured as an insecure registry inside the guest and still needs a matching IP or CIDR in `egress.allow`.

### `sbxr config path`

Prints the sbxr configuration directory.

### `sbxr config edit [file] [--editor <command>]`

Edits `config.yaml` by default. A file may also be `hosts/<name>.yaml` or `presets/<name>.yaml`.

The command creates a mode-0600 file in a private temporary directory, runs `--editor`, `VISUAL`, or `EDITOR`, validates the result, and sends the original SHA-256 with `Config.Write`. A concurrent edit fails with exit code 73.

### `sbxr config validate`

Validates `config.yaml` and every user host and preset file.

### `sbxr config fmt [--check]`

Formats every configuration file while preserving comments. `--check` makes no changes and returns exit code 65 when formatting is needed.

### `sbxr config show --effective [--host <name>]`

Shows the merged built-in defaults, global defaults, host file, and presets. Every value includes its source file and line or its built-in default source.

### `sbxr config status`

Shows whether each host VM's effective config is applied, rejected, or waiting for restart.

### `sbxr config migrate`

Migrates every configuration file to the current format through validated daemon writes.

## Daemon commands

The CLI normally starts the daemon on demand. It launches `sbxr __daemon` in a new session, redirects its standard streams to the daemon log, and waits for `daemon.sock` for a bounded time.

The installed user unit restarts the daemon after a crash and the new daemon adopts running host VMs. Open Docker and shell connections reset during adoption.

### `sbxr daemon status`

Shows daemon version, PID, uptime, and host VM summaries.

### `sbxr daemon stop [--yes]`

Stops every host VM and requests an intentional daemon shutdown.

### `sbxr daemon uninstall [--yes]`

Stops every host VM and the daemon, then removes the daemon user unit.

## Exit codes

| Code | Error code           | Meaning                                                                       |
| ---: | -------------------- | ----------------------------------------------------------------------------- |
|    0 |                      | Success.                                                                      |
|   64 | `usage`              | Invalid arguments, flags, or missing non-interactive input.                   |
|   65 | `config_invalid`     | Configuration did not parse or validate.                                      |
|   66 | `not_found`          | A requested host VM or resource does not exist.                               |
|   69 | `daemon_unreachable` | The CLI could not connect to or start the daemon.                             |
|   70 | `assertion_failure`  | An internal invariant failed.                                                 |
|   73 | `conflict`           | The requested state conflicts with an existing resource or concurrent change. |
|   77 | `policy_denied`      | A configured security policy denied the request.                              |

For `egress allow --last`, exit 66 means no denied event exists. Exit 77 means the last denial cannot be overridden safely, including every credential safety denial. A missing credential or container report exits 66. Invalid credential or rule syntax exits 64. A config validation failure exits 65, and a concurrent config edit exits 73.

JSON errors are written to stderr:

```json
{ "error": { "code": "not_found", "message": "host does not exist" } }
```

See [Exit codes](exit-codes.md) for the stable contract.
