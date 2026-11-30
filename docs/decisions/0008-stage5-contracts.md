# 0008: Stage 5 contracts (idle and wake milestone)

Stage 5 builds on decisions 0003-0007. Security precedence, credential isolation, explicit image upgrades, and the no-test-doubles rule remain unchanged.

## G1. Activity ownership

Each admitted operation receives a lifetime token before asynchronous dispatch. Release it once, after its last worker or stream ends. Tokens do not expire. Counts and mutation sequence share the per-host admission lock. A boot/runtime epoch makes late release harmless. Every activity transition advances the sequence, including an open and close between snapshots.

Use fixed activity kinds. Counts describe overlapping reasons, not a total number of unique users.

- `docker_connections`: physical Unix accept through final close, including silent peers, keep-alive, events, logs, queued wake, and hijacked streams.
- `guest_docker_connections`: count in-flight guest Docker requests through response completion and hijacked or upgraded streams through final cleanup. An idle public guest Unix/vsock connection between requests is diagnostic data, not activity. This does not change the external physical Unix admission rule or private-engine peer accounting.
- `containers`: running, paused, restarting, and live-restore tasks.
- `builds`, `buildkit_sessions`, `exec`, `attach`: actual guest work and session lifetimes. Exec creation alone is not execution. Detached work remains active until positively complete.
- `published_tcp`, `published_udp`: accepted relays, including pending backend connect, and UDP peer sessions until their existing expiry. A bound listening socket is not activity.
- `egress_tcp`, `egress_udp`, `dns_queries`: guest-origin processing from admission through final cleanup, including classification, denied flow cleanup, HTTP, raw TLS, intercepted H1/H2, and dedicated DNS paths. An idle intercepted downstream connection remains activity.
- `host_shell`, `host_rpc`: complete shell sessions and user operations that actually use or mutate a live VM.

Backend idle pools, metadata reads, agent health/activity observation, internal engine event subscriptions, resolver checks, and continuity maintenance do not count. Passive status/list/config reads and audit follow neither wake nor prolong VM life. A live mutation counts during its live-VM work; writing desired configuration for an off VM does not boot it.

Sources: `PROMPT.md:187-190`; `internal/local/dockerapi/endpoint.go`; `internal/guest/dockerproxy/`; `internal/host/network/{flows,publish,stack}/`; `internal/host/egress/intercept/`; `internal/local/daemon/rpc.go`.

## G2. Guest observation

Use versioned, bounded guest control messages in `internal/proto/guestapi`. `Activity` returns protocol version, boot ID, observer epoch, mutation sequence, fixed counts, completeness, and a finite reason code. Epoch changes on agent/proxy observer restart or lost event coverage.

The agent and proxy exchange observations through one private, bounded IPC protocol with one admission owner. Do not poll a shared file or infer proxy activity from agent sockets. Establish engine events before the baseline inventory, reconcile races, and periodically reconcile authoritative state. A short start/die invalidates quiet time even when both surrounding inventories are empty.

Poll healthy running guests once per second with a one-second request deadline. A snapshot expires three seconds after host receipt. Use monotonic host time, not guest realtime. Missing events, failed reconciliation, incompatible images, overflow, unclassified outstanding work, or mismatched identity means unknown and resets quiet time. Recovery requires a full new interval.

Do not equate client EOF with build completion. Prove completion against the pinned Docker/BuildKit implementation. Public proxy fencing alone is insufficient if private engine ingress can start work during the proof. Instrument or fence supported private ingress, or retain unknown. Do not replace a guest image silently to obtain this protocol.

### Coordinator clarification, 2026-11-30

Idle accounting protects work that someone can still consume. Keep the VM running while any of these conditions holds:

1. A build client is connected through the proxy or private engine socket. Count that connection through final close.
2. A history-recorded solve is not terminal. Count it even after the client disconnects or dies, until engine history reports a terminal result.
3. A BuildKit executor process is alive. Count it as `builds` activity regardless of the client or history state.

For an `Internal=true` solve, closing the client connection cancels the Solve RPC context and leaves no consumer for the result. Engine-only cleanup without a live executor needs no separate idle hold. This is not a claim that cancellation completes all work synchronously. For example, buildx uses internal solves for [`--call`](https://github.com/docker/buildx/blob/v0.39.1/build/opt.go#L676-L679) and [HTTP-source fetches](https://github.com/docker/buildx/blob/v0.39.1/build/url.go#L27-L45). The [pinned solver](https://github.com/moby/buildkit/blob/v0.35.1/solver/llbsolver/solver.go#L303-L319) uses the RPC context. After a full uninterrupted G4 quiet interval (15 minutes by default), stopping may lose cache warmth from a cancelled operation, not a result a client could still receive.

A healthy, replayed and reconciled event feed plus successful history and executor inventories establishes build coverage. All other G2 observations and G3 fence checks still apply. An unobservable internal history record is not an inventory failure. Report unknown on a real feed gap or failed inventory; do not treat a failed read as zero.

Apply the same consumer rule to forwarded Docker API requests. Distinguish metadata, request-bound operations, and operations that create independently observed engine work. Count request-bound operations from admission until their response stream ends or the client disconnects. Forward cancellation to the engine. For example, the pinned image router passes the request context into [pull](https://github.com/moby/moby/blob/docker-v29.10.1/daemon/server/router/image/image_routes.go#L65-L117) and [push](https://github.com/moby/moby/blob/docker-v29.10.1/daemon/server/router/image/image_routes.go#L226-L240). HTTP response headers do not mean a transfer is finished. Retain independent container, exec, history and executor counts after the client leaves.

An unknown method or path makes the observation incomplete while that request is open, not for the rest of the boot. Advance the mutation sequence on admission and final release, even when both occur between observations. After the last unknown request closes, require complete observations and a new full G4 quiet interval before preparing to stop. Do not clear unrelated inventory or provenance failures.

## G3. Conditional idle shutdown

Track admission and engine work separately. Count a public Docker client, shell scope, delegated work unit, or non-proxy private-socket peer while it is live. After that principal goes away, use engine state: running, paused, or restarting containers, running execs, and embedded BuildKit solves until terminal history. A `docker-container` builder also has a running container. These checks do not depend on which socket submitted a build. A successful idle transition requires both sets of counts to be zero, complete observations, and an unchanged identity and sequence. An exhausted restart policy is not pending work.

Classify systemd units by the work they own or can start. A `.service` or `.scope` can own processes. An active `.socket`, `.timer`, or `.path` can schedule future service work even when no process runs. Count transient, new, or changed active/activating units of those types, and block on their pending definition reloads. Exclude `init.scope`: systemd places PID 1 itself there for the manager's lifetime. A mount, device, swap, target, slice, or automount describes runtime state or groups other units, not independent user work. Do not treat a new network device or changed mount table as a workload. See [systemd.scope(5)](https://www.freedesktop.org/software/systemd/man/latest/systemd.scope.html) and [systemd.special(7)](https://www.freedesktop.org/software/systemd/man/latest/systemd.special.html).

Cross-check systemd state against cgroup v2 `cgroup.events` in `system.slice`, `user.slice`, and the guest shell slice. A populated service or scope owns live work even if systemd reports it inactive. An unowned process, an unmatched populated unit, or a failed inventory cannot establish idle. This also catches shell children after their terminal closes.

`PrepareIdleStop` carries expected boot ID, observer epoch, and mutation sequence. The guest closes new public admission, checks admitted work and authoritative engine state, and returns a short-lived, one-use fence tied to those identities. Busy or unknown returns no usable fence.

After preparation, the host compares zero host activity, unchanged host sequence, guest freshness/identity, configuration revision, and lifecycle epoch under the admission lock. A new host operation before this commit invalidates the candidate even if that operation already ended.

Persist stop intent before issuing conditional shutdown. `CommitIdleStop(fence)` must atomically consume the still-valid fence in the guest and recheck its conditions. Expiry invalidates the fence before reopening admission. Abort reopens admission when the host abandons preparation. Duplicate commits are idempotent and cannot stop a later boot.

Never call unconditional guest shutdown or force-kill merely because idle preparation once succeeded. Failed or uncertain commit stays stopping/unknown until reconciled. Preserve process identity, never create a second VM while the first may live, and restore usable admission only after reconciliation. Explicit administrative stop retains its existing authority.

Arrivals after host commit queue for the next usable generation and cannot reach the outgoing VM. Guest arrivals during preparation either invalidate it or wait behind admission. Published-port and egress arrivals cannot enter a committed draining generation.

### Coordinator clarification, 2026-11-30: prepare deadline

The one-second G2 deadline applies to `Activity` polling. `PrepareIdleStop` has a separate **10-second deadline**, measured from dispatch on the host's monotonic clock. Close guest admission before taking one inventory of each source: engine replay and reconciliation, build history, executors, units and cgroups, and private engine peers. If prepare times out or fails, abort the reservation and reopen admission. It cannot authorize shutdown.

Start the returned fence's validity period at successful prepare completion, not at dispatch. `CommitIdleStop` still checks the live fence and performs its own final recheck. Record elapsed prepare time in the lifecycle audit for successful and failed prepares.

## G4. Idle timeout

`idle_timeout` defaults to `15m`. Global defaults and per-host overrides keep existing precedence. Zero disables automatic stop; negative values are invalid.

Start the interval only after readiness and complete observation establish quiescence. Use monotonic observable time. Suspend, unknown observation, or renewed activity resets the proof. Never credit suspended or unobserved time.

A successful positive-to-positive live reload recalculates from the same uninterrupted quiet start. A newly due timeout runs the full fence check, not an unconditional stop. Disabling cancels the candidate; re-enabling starts a fresh interval. Epoch-check late timer callbacks.

Source: `internal/local/config/{types.go,effective.go,validate.go}`.

## G5. One shared transition

One coordinator per host owns start, explicit stop, idle stop, adoption, and recovery. It owns one daemon-context wake future, not a client-context start. Never hold its admission lock across guest, disk, helper, or network I/O.

The physical Docker endpoint belongs to the supervisor. Keep its socket and inode through VM stop and boot. Close it only when the supervisor/daemon closes or the host is removed.

Queue at most 128 Docker clients per host during transition. Do not buffer complete requests. Bound stop by the existing stop deadline and boot-to-ready by 120 seconds after stop completes. Individual cancellation removes only that waiter. If all callers cancel after spawning, finish the bounded attempt and then use normal idle policy.

All followers receive one terminal attempt result. Failure closes unforwarded Docker connections without inventing HTTP framing. RPC returns stable retryable `wake_failed` or `wake_timeout` errors with static messages. Never replay partially forwarded bytes. One second of cooldown follows failure; queued followers do not automatically create a retry storm. Separate hosts remain independent.

Sources: `internal/local/daemon/host.go:1097-1165,1315-1380`; decision 0004 D3.

## G6. Readiness and security generations

Release queued clients only after verified boot identity, Docker/proxy readiness, active network policy, required clock synchronization, and Stage 4 public trust/default publication. Use the latest committed effective configuration, with restart-only keys retaining pending-restart behavior.

Serialize or stage reload, CA rotation/revocation, credential changes, and readiness publication. Recheck config, trust, and credential generations at release. Reject late acknowledgments from old generations or boots. Do not prefetch real secrets just to declare readiness.

Decision 0007's explicit degraded CA behavior remains possible only with affected interception closed. No raw fallback, stale CA fallback, weakened destination checks, or widened policy is allowed.

## G7. Suspend and resume

Use native physical-host power notifications. Invalidate quiet proof and uncommitted fences on suspend, resume, lost event coverage, and detected suspend gaps. Do not veto physical sleep.

Resume refreshes running VMs without restarting them. It never boots an off VM. Preserve guest boot ID, IPs, gateway, and resolver addresses `10.200.0.1` and `fd00:5b58::1`. A stop committed before sleep remains committed.

Refresh DNS and time before allowing dependent new decisions. Invalidate time-sensitive credential caches when elapsed TTL cannot be established safely. Never extend a secret TTL by suspended time. Existing connections may fail after route changes; compliant new DNS and egress must recover without a VM restart.

## G8. Resolver change detection

Keep authoritative query-time upstream reads. Add one daemon-wide effective-resolver comparison, active only while VMs run, with detection within two seconds of healthy runnable time. Compare scoped/supplemental configuration and the explicit override, not just one default server list.

Read immediately on resume, reconnect, and before first dependent use after a gap. At query admission and before binding/answer commit, compare effective resolver generation. A changed configuration invalidates cached answers and policy bindings. A late reply from an old generation cannot repopulate them.

Read failure makes affected DNS-dependent decisions fail closed until fresh state returns; do not silently use stale or public fallback DNS. Preserve Linux stub handling and atomic file/symlink replacement behavior.

Native dynamic-store/inotify hints may be added later to this same refresh path. They do not replace authoritative reads or the bounded fallback. Do not introduce netlink or resolved D-Bus as the sole DNS change source.

Sources: `internal/local/daemon/egress.go:133-179`; `internal/platform/{darwin,linux}/dnsconfig/`; decision 0006 E2-E4.

## G9. Power APIs and clock synchronization

Use existing `purego v0.11.3`, `godbus/dbus/v5 v5.2.4`, and `x/sys v0.50.0`. No new module or guest NTP dependency is required.

On macOS use `IORegisterForSystemPower` on a dedicated locked-thread CF run loop. Retain callbacks and native handles. Promptly acknowledge `CanSystemSleep` and `SystemWillSleep` through `IOAllowPowerChange`. Queue recovery on `SystemHasPoweredOn`; do not perform blocking work in callbacks. Deregister and release native resources on shutdown.

On Linux subscribe to the system-bus logind `PrepareForSleep(bool)` signal with checked sender, path, interface, and body. Reconnect, resubscribe, and refresh after service/bus replacement. No inhibitor or interactive permission request is required.

Use suspend-inclusive versus suspend-exclusive monotonic clocks to detect missed sleep where supported: Linux `CLOCK_BOOTTIME` versus `CLOCK_MONOTONIC`, Darwin continuous versus absolute time. Do not confuse a realtime adjustment with sleep. Missing native services use this fallback and report degraded coverage.

Use a boot-scoped, replay-resistant host-to-guest time sample/adjust RPC on readiness, adoption, and resume. Bound request age and RTT. The guest changes only `CLOCK_REALTIME`; allow forward and backward correction when skew exceeds 250 ms, then verify with a fresh sample. Target error is at most one second, within five seconds of usable agent reachability after notification. A ten-second running-only check must recover within fifteen seconds of usable scheduling when notification is missed. An unresponsive agent is reported, not promised a timing guarantee.

Verify host origin on both VMM backends before enabling clock or fence controls. Reject guest-local callers. If transport peer identity is insufficient, authenticate the control channel; a caller-provided role or boot ID alone is not authentication. Never expose privileged time controls through Docker, guest networking, or guest-to-host services. Do not change the physical clock or allow external NTP to bypass policy.

Sources: `go.mod`; [Apple QA1340](https://developer.apple.com/library/archive/qa/qa1340/_index.html); [logind Manager](https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.login1.html); `internal/guest/agent/vsock_linux.go`.

## G10. Status

Keep lifecycle state separate from idle phase: `off`, `disabled`, `unknown`, `busy`, or `countdown`. Lifecycle exposes stopping and waking. Return a coherent cached snapshot without guest probes.

Show sorted nonzero activity kinds/counts, finite unknown reason codes, and remaining duration/deadline only in countdown. Keep existing process/memory fields. Show last successful wake UTC timestamp and wake duration, plus the latest attempt outcome. Wake duration runs from admitted triggering demand to safe readiness. History is daemon-lifetime; fields are null when unavailable, including after restart.

No workload names, commands, URLs, credential identities, secrets, or raw errors appear in these fields. Human and JSON output share semantics.

## G11. Lifecycle audit

Emit `idle_stop_started`, `idle_stop_completed`, `idle_stop_failed`, `wake_started`, `wake_ready`, and `wake_failed` once per transition, not per waiter. Include host identity, attempt/runtime epoch, finite reason/outcome, and bounded duration. Distinguish idle timeout, manual action, and recovery.

Use allowlisted fields and existing sanitization. Keep lifecycle events out of denied-egress views. Audit write failure neither authorizes traffic nor repeats a transition.

Source: `internal/host/audit/event.go`.

## G12. Crash/adoption safety

Persist desired lifecycle intent atomically before irreversible action. On adoption reconcile actual process identity and guest state against that intent before admitting work. An intentionally idle-stopped VM must not reboot just because the daemon restarted.

A crash between prepare, persisted stop intent, conditional commit, and verified exit must neither kill newly admitted work from an expired fence nor spawn a duplicate VM. Unsupported old guest protocols leave idle unknown, with an explicit upgrade remedy.

## G13. Crash directory

Resolve `crashDir` through a state-only helper in `internal/local/paths`, then append `crash`. Share the existing absolute-XDG/default rules. Do not make crash reporting depend on runtime-directory availability or change private directory/file modes. Preserve relative-XDG, missing-home, and failure-path tests.

Sources: `cmd/sbxr/crash.go:17-45`; `internal/local/paths/paths.go`; `cmd/sbxr/crash_test.go`.

## G14. Shell resize

Count `Host.Shell` from admission before wake through PTY and stream cleanup in Stage 5.

Reserve `Host.ShellResize` on a separate authenticated control connection. The shell opening reply supplies an opaque, unguessable session capability bound to the opening peer and current runtime. The resize message carries that capability and bounded nonzero rows/columns. Validate it before calling the existing guest `shell-resize`. Teardown invalidates it. Resize of an expired session returns a static error and never wakes a VM.

Send initial terminal size and coalesce `SIGWINCH` when implementing the CLI follow-up. Never put control JSON into raw terminal bytes. Resize shares the primary shell lease and cannot extend a dead session. The resize UI is deferred; shell activity correctness is not.

Decision (2026-11-29, recommended option accepted): implement the CLI resize as a focused follow-up right after the Stage 5 gate passes and before Stage 6. Stage 5 must still count shell activity correctly.

Sources: `internal/local/daemon/rpc.go:400-462`; `internal/guest/agent/shell.go:41-80`.

## G15. Gate and platform matrix

Every activity kind must keep the actual host VM up beyond its timeout. After all activity closes and complete observation resumes, a full quiet interval must stop it. Requests during committed shutdown and boot share one wake on the unchanged Docker socket.

Pure logic uses unit/race/fuzz tests with explicit input values. Product behavior uses real sockets, real VM processes, real dockerd/containerd, and the real binary. No replacement activity observer, fake engine, mocked clock adapter, or fabricated successful readiness may establish the gate.

Run `mise run ci`, `mise run test:vm`, and the repository's e2e task under the integration owner. Complete the stage on local macOS arm64 and hosted Linux amd64. Linux arm64 must compile/lint now; its full runtime pass follows Stage 6. Do not run Lima verification for Stage 5.

Keep Stage 3/4 security gates unchanged. Any future macOS keychain test must use both same-process `SecKeychainSetUserInteractionAllowed(false)` and per-query `kSecUseAuthenticationUIFail`. Never touch the login keychain or run a step that may prompt. Use explicitly selected non-keychain fixtures for new idle tests.

### Coordinator clarification, 2026-11-30: memory measurement

`mise run test:e2e` measures paired VM-off and idle VM-on physical memory and wake time. It prints and saves the JSON, including sample count, median growth, spread, and wake times. Measurement errors fail the test. A busy development host is not suitable for deciding whether the 512 MiB hard limit was met, so exceeding that limit does not stop the remaining e2e scenarios.

Before root image stripping, Stage 6 runs `mise run test:measure` on a quiet physical host. This task runs the same paired measurement, reports against the 384 MiB target, and enforces the 512 MiB hard limit. Use system-wide memory growth, not configured guest memory or worker RSS. The dedicated task writes `artifacts/measure/stage5-measurements.json` by default. See `PROMPT.md` (Memory and Tests) and decision 0001 (Stage 6).

Sources: `PROMPT.md:250-267`; decision 0001 Stage 5; user platform and no-keychain-UI decisions dated 2026-11-29.
