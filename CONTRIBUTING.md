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

Run end-to-end tests separately. Set `SBXR_E2E_SHARD` to select a shard from `e2e/internal/suite/registry.go`:

```bash
mise run test:e2e
```

Verify Linux image metadata, including a read-only loop mount, on the native architecture:

```bash
bash scripts/ci/image-metadata-test.sh arm64
```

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

Use the existing `release-promotion` environment with required reviewers, its `TAP_DEPLOY_KEY` secret,
and deployment restricted to tags matching `v*`. Do not replace it with an unprotected environment.

Create and push an annotated stable `vMAJOR.MINOR.PATCH` tag:

```bash
git tag -a v1.2.3 -m "Summary."
git push origin v1.2.3
```

Lightweight tags, prereleases (including RCs), build metadata, and leading-zero version components fail.
Only stable versions may enter publication, compatibility promotion, and the security monitor.
The tag message opens the release notes.
Before approving the `release-promotion` environment, the approver runs this on a physical Apple Silicon Mac:

```bash
scripts/ci/verify-release-local.sh <run-id>
```

The script downloads immutable artifact IDs, checks their ZIP digests and producing attempt, validates both OCI
layouts, and runs the exact installed archive with a real VM. Retain its artifact IDs/digests, archive SHA-256,
guest index digest, and the Linux KVM and physical Mac quickstart logs with the approval.
Do not approve without both boot results. Linux arm64 has build/load checks only. Hosted macOS does static,
signing, upgrade, and formula installation checks, not the physical Mac boot gate.

The quickstart seeds the unpublished index inside its new private profile using the normal guest verifier.
It checks the installed binary's doctor identity, a second boot with persisted Docker state, and process cleanup.
The runtime has no development payload override or workspace binary substitute.

Only the protected, serialized `publish` job has package write permission.
It preflights immutable tag collisions and the compatibility version, pushes sources first, and verifies anonymous
source and guest pulls before promoting `compat-1`, publishing host archives, and updating the tap last.
For the first publication, GitHub may create the package as private. In GitHub package settings, change
`albertsko/sbxr-guest` visibility to public, then rerun only failed jobs.
Keep the original successful assemble and verification jobs: their immutable artifact IDs remain the inputs.
Never rerun producers to fix visibility. Live roots are not reproducible.
If candidates change, require new verification and approval. Never delete or retag a partially published version.
An identical digest resumes safely. A different digest at the same version or an older compatibility promotion fails.
Local publication tests use only a loopback registry and never create releases, tags, or tap commits.

The workflow `needs` graph replaces the old job-name mirror and producer tag gates.
There is one producer train and one candidate assembly. No second assembly or installer may substitute checked bytes.

Release roots always use fresh signed Ubuntu and Docker indexes. The guest Ubuntu base is digest-pinned in
`images/packages.env`, unlike the intentionally unpinned libkrun build image.
The image follows [Docker's Ubuntu install guide](https://docs.docker.com/engine/install/ubuntu/) and
[Ubuntu's package management docs](https://documentation.ubuntu.com/server/how-to/software/package-management/),
with Docker versions pinned in `images/packages.env`.
Keep old source manifests and historical source assets available.
Before approval, demonstrate relinking Ubuntu's static tini against the supplied libc source and retain the
commands and results. Source collection and `docker run --init` alone are not a relinking demonstration.

The daily/manual `update.yml` security job files one issue per published guest digest for newer Ubuntu
security-pocket packages or any newer Docker vendor build. Review the versions, update vendor sources and
notices with any Docker pins, and cut a patch `v*` through the same release gates. A failed comparison is
not a clean security result. See [guest delivery](docs/guest-delivery.md#sources-and-package-alerts).
Kernel/library updates use one PR, not separate producer releases.
The [image package-removal results](images/README.md#package-removal-results) record actual workload evidence.
Keep the amd64 shutdown hook until native amd64 normal/idle shutdown and worker-exit evidence supports removal.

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
