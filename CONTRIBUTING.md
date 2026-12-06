# Contributing

## Base

Use [github.com/albertsko/go-kickstart](https://github.com/albertsko/go-kickstart) as the role model for layout,
tasks, and tooling.

## Setup

Install the tools:

```bash
mise install
```

Run a task with:

```bash
mise run <task> [args...]
```

Without a `default` task, bare `mise run` opens the task picker in a terminal.
Outside a terminal, it lists tasks and exits with status 1.
Put executable file tasks in `tasks/` with descriptions in `#MISE` headers.

Before considering a change complete, run:

```bash
mise run ci
```

The legacy VM and end-to-end runners are retired. Replacement root-module shards will land with the VM core.
A skipped hardware test is not boot evidence.

## CI

Target 10 minutes or less per job on pull requests and `main`. This is a soft limit.
Exceptions are the guest-kernel build, libkrun build, and cold guest-image build.
CI installs tools configured in `mise.toml`. Put CI Bash in `scripts/ci/`.
Workflow steps call scripts, mise tasks, or actions instead of multi-line `run:` blocks.

- Use `pull_request` for PRs, never `pull_request_target` or `workflow_run`.
- PR jobs only restore caches. Only `main` pushes and tags save caches. Hash every cache input in the key.
- Set top-level `permissions: {}` or `contents: read`. Grant wider permissions only to jobs that need them.
- Keep secrets out of PR jobs. Pin third-party actions to full commit SHAs.
- Set `persist-credentials: false` on checkout. Pass untrusted values to `run:` through `env:`.
- Require zero `jactionlint` findings.

## macOS

GitHub macOS runners can be hard to get. If you have access to a Mac, prefer local macOS verification.

## Releases

The v0.1 guest and compatibility producers are retired. Release wiring returns with the v0.2 default image.
Keep historical binary and source assets available. Preserve the protected `release-promotion` environment.

## Boundaries

Keep the package boundaries enforced by depguard in [`.golangci.yml`](.golangci.yml).
`internal/build/...` imports only the standard library and `internal/build/...`.
Outside that tree, only `cmd/sbxr-build` may import it.

## Style

Keep Bash flat and procedural, with top-to-bottom steps, guard clauses, and no nested functions.
Use `set -euo pipefail`. Keep ShellCheck and shfmt clean.
Put short comments about one line at the end of that line. Keep lines within 120 columns.

## Commits

Use Conventional Commits for commits and pull request titles. Mark breaking changes with `!`.
The squash merge uses the pull request title.
