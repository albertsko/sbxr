# 0007: Stage 4 contracts (credentials milestone)

Status: approved by the coordinator on 2026-11-29. Based on `257db7d`. Contracts 0003 through 0006 still apply. This milestone implements `PROMPT.md` Credentials, Egress proxy, and CA trust in containers. It preserves every Security rule and the approved recipient and backup scope in 0001 Q3 and Q4.

## F1. Config and credential identity

- Keep the existing credential shape: `name`, `domain`, `header`, `template`, `source`, and optional rule-level `ttl`. Exactly one source is selected. Rule-level `ttl` describes that source's cache lifetime.
- Credential domains are exact ASCII DNS names, including valid IDNA A-labels. Normalize case and one trailing dot as in 0006 E1. Reject Unicode input, wildcards, IPs, ports, URLs, empty labels, and invalid DNS lengths.
- Names are unique. Canonical `(domain, header)` pairs are unique, with case-insensitive header comparison. Different headers may share a domain.
- A template contains exactly one literal `{secret}`. Reject routing, framing, hop-by-hop, proxy, upgrade, trailer, and pseudo-header targets. Validate the template and rendered field value. Reject controls, CR, LF, NUL, empty secrets, and oversized values.
- Credential rules do not grant egress permission. Credential rules and `ca_trust.inject` are live. `ca_key_store` is host-only, restart-required, and forbidden in `defaults:`.
- Keep whole-effective-config validation, token-safe errors, comment-preserving edits, and last-good-config reload behavior. Config and diffs contain references, never secret values. `cred add` resolves command `argv[0]` to an absolute physical-host path. Hand-edited relative executable paths are invalid.

## F2. Sources and cache

- The daemon resolves sources lazily through a Go interface. Source kinds are `keychain`, `command`, and `file`. The interceptor does not depend on a source kind.
- Resolution has a 5 s default deadline and a 16 KiB output limit. Command timeout is configurable up to 30 s. Bound simultaneous resolutions and all native calls.
- Command sources run direct argv with no shell, closed stdin, no TTY, bounded stdout, and discarded stderr. Their explicit environment never inherits arbitrary daemon variables: it always contains `LANG=C`, `LC_ALL=C`, and `PATH=/usr/bin:/bin`; adds `HOME`, `USER`, and `LOGNAME` from the daemon user's passwd entry; adds `TMPDIR` from the daemon environment on macOS when set; and adds `XDG_RUNTIME_DIR` and `DBUS_SESSION_BUS_ADDRESS` from the daemon environment on Linux when set. When Linux has `XDG_RUNTIME_DIR`, lacks `DBUS_SESSION_BUS_ADDRESS`, and `$XDG_RUNTIME_DIR/bus` is a socket, derive `DBUS_SESSION_BUS_ADDRESS=unix:path=$XDG_RUNTIME_DIR/bus`. Timeout terminates descendants and bounds pipe cleanup. Commands must be trusted noninteractive programs. sbxr never initiates authentication UI.
- File sources use checked, non-symlink paths and nonblocking no-follow opens. The opened file must be regular, owned by the daemon user, and exactly `0600`. Its parents must not permit untrusted replacement. Remove at most one final LF or CRLF from command and file output. Preserve other bytes and validate them.
- Cache successful values only, in daemon memory, separately for each host VM and credential. TTL defaults to 5 minutes and starts at successful resolution. Zero means no reuse. Never cache errors or serve expired values.
- Coalesce positive-TTL misses only for the same rule revision. Rule change, removal, host removal, and daemon restart invalidate entries. Discard late results from invalidated work. Unchanged rules may retain unexpired entries.
- `cred test` resolves inside the daemon without reading or filling the cache. It prints success and source kind only on success. Failures use static reason codes, never provider errors or command output.

## F3. Native stores without prompts

- macOS uses cgo-free Security.framework calls loaded from absolute system framework paths in a killable private helper. Use the selected legacy keychain and exact service/account pairs. The daemon verifies the helper's pinned final artifact digest, safe installation path, and supported protocol before use. Never resolve the helper through `PATH`.
- Before any keychain operation, the helper disables process interaction with `SecKeychainSetUserInteractionAllowed(false)` and checks that suppression succeeded. Every applicable query sets `kSecUseAuthenticationUI` to `kSecUseAuthenticationUIFail`. Enforce no UI for reads, writes, deletes, and CA migration. An operation without a qualified no-UI path is unavailable, not permission to prompt. Bound the whole operation with a killable process deadline. A Go context timeout alone is insufficient.
- User-owned credential items must already authorize the installed helper. sbxr neither requests approval nor changes their ACLs or partition lists. Removing a credential rule does not delete its item. CA mutations are limited to positively identified sbxr-owned, non-syncing items.
- Routine daemon upgrades preserve the helper's exact signed bytes. A changed helper identity is an explicit transition announced in the release notes: the item owner authorizes the new helper outside sbxr, and until then affected requests fail without prompting. Never collect a keychain password, broaden item access, silently renew grants, or retain a vulnerable helper to preserve compatibility.
- Qualify real installed helper access and owned-item lifecycle on supported macOS versions in isolated hosted CI, including both distribution layouts, relocation, cold restart, old-install removal, locked and approval-required states, and changed-helper failure. Real keychain operations and helper identity or certificate signing experiments are opt-in and run only in a hosted macOS CI job on disposable runners. Developer Macs never run them; `mise run ci` skips them locally.
- Ad hoc `codesign --sign -` of daemon and test binaries solely to add the virtualization entitlement is allowed and required on developer Macs for the VM and e2e gates. It does not access keychain items. Never run `/usr/bin/security` item or search-list commands, real-keychain tests, or signing experiments with certificates or identities on a developer Mac.
- Linux uses the user's authenticated session D-Bus and Secret Service. Select exact, unambiguous, unlocked items. Negotiate encrypted sessions. Never invoke `Unlock`, `Prompt`, or an interactive helper. A returned prompt object is failure, not permission to prompt.
- Missing session, missing item, locked store, approval required, timeout, unavailable provider, helper integrity failure, protocol mismatch, and launch failure have distinct safe reasons and fixes where observable. Never fall back to another source or store. An ambiguous authentication failure is not proof that an upgrade changed authorization.

## F4. CA identity and storage

- Create one ECDSA P-256 CA for each new host VM. Persist its stable VM identity, generation, public certificate, active store, and fingerprint. Keep that CA across restarts for the VM lifetime. A host VM never shares another VM's key.
- The default file store uses a checked `0700` per-VM private directory and exclusive, no-follow `0600` key creation. Check owner, mode, type, and path components on reopen. Sync staged files and directories before publishing a generation.
- Set and verify backup exclusion before writing private bytes. Support Time Machine and explicitly named Linux backup tools, as approved in 0001 Q4. A `CACHEDIR.TAG` alone is not proof. Do not enable file-store creation when the selected supported exclusion cannot be verified.
- The public certificate lives in a separate public-only directory. Private keys never enter guest RPC, shares, exports, logs, process arguments, or guest launch configuration.
- The optional keychain store holds daemon-owned, non-syncing private key items. Key and public certificate must match before interception starts.
- A previously provisioned missing key is an error requiring restore or explicit rotation. Never generate on load. Pre-Stage-4 placeholder directories require a recorded one-time provisioning transition, not loss recovery.

## F5. Migration, rotation, and degradation

- Apply a store change at the next actual host VM start, not adoption. Journal the transition. Copy the existing key, read it back, verify its public identity, commit the active store, then remove the old copy. Recover incomplete cleanup without silently selecting a different store.
- Serialize create, migrate, rotate, and remove. Delete owned CA generations on removal. Record pending cleanup when an external store is unavailable.
- `ca rotate <host>` stages a new generation, replaces public bundles coherently, invalidates old leaves and TLS sessions, closes intercepted connections, and lists containers that need restart. Restarted containers and re-exported bundles use the new generation.
- Do not enable a new generation while guest publication is incomplete. Report pending publication explicitly. If the VM is stopped, persist pending publication and complete it before interception at its next start.
- Store failure disables credential interception, not unrelated policy-allowed passthrough. Never downgrade a credential flow to raw relay. Observe keychain health before signing and forwarding. On observed lock or unavailability, revoke loaded signer, leaf cache, and affected connections.
- Status names desired and active store, generation, fingerprint, pending work, cause, and fix. It never reads out private material.

## F6. Decision: no CA name constraints

- Keep the VM-local root unconstrained. Credential domains are live config. Adding a domain must not rotate the CA or reinstall every consumer's trust anchor.
- Root name constraints are not a portable trust boundary. RFC 5280 section 6.1.1 treats trust-anchor inputs separately from certificate-path validation. A constrained intermediate does not constrain a stolen root key.
- Issue only short-lived, single-DNS-SAN server-auth leaves for eligible credential origins. Confine signing to the daemon. Never install the root in the physical host's trust store.
- Revisit constraints if domains become fixed for a CA generation or a constrained signing store becomes available. This decision does not replace exact request checks or VM isolation.

## F7. Flow selection and TLS

- Preserve 0006 policy precedence, resolver binding, and the original numeric destination. Policy allow is necessary but does not authorize credential injection.
- Intercept only TCP TLS on port 443 with a visible, currently resolver-bound SNI matching an active credential domain. Replay classification bytes exactly once. Recheck SNI during the handshake.
- DNS fallback, IP allow, plaintext, UDP, and hidden ECH identity never authorize injection. Deny a targeted flow that cannot meet interception requirements. Plain HTTP naming a credential domain receives an HTTPS-required denial. Initially reject targeted ClientHellos carrying ECH, including GREASE.
- Untargeted allowed traffic keeps Stage 3 passthrough behavior. Adding a credential rule closes existing passthrough flows for that origin so they cannot retain the old treatment.
- Negotiate only `h2` and `http/1.1` downstream. Absent ALPN permits H1. Disable downstream session resumption initially. Bound handshake time, connections, streams, headers, and body buffering.
- Cache leaves by VM identity, CA generation, and exact name. Clip leaf validity to CA validity. Never expose a guest signing API.
- Dial only the admitted numeric address through the live policy gate. Verify upstream chain, time, and exact DNS name with physical-host trust. Never trust the sbxr CA upstream, disable verification, follow ambient proxy settings, or re-resolve the authority.
- Pool upstream connections only within the VM, numeric destination, exact origin, and active generations. No cross-origin coalescing. Verify TLS before sending request bytes.

## F8. Every decrypted request

- Every request must name the credential domain and handshake SNI. Its effective HTTPS port must be 443 and match the original destination.
- H1 requires origin-form and one unambiguous `Host`. Validate bounded raw request heads before normalization can hide absolute-form or duplicate authorities.
- H2 requires HTTPS and a nonempty matching `:authority`. Reject any regular `Host` field, including one equal to `:authority`, in the initial supported profile. Wire tests must prove the parser preserves enough evidence for these checks.
- Reject CONNECT, extended CONNECT, upgrades, WebSocket, request trailers, ambiguous framing, userinfo, malformed ports, and duplicate authorities. Never turn a decrypted connection into an opaque tunnel.
- An authority mismatch denies and closes the connection, including concurrent H2 streams. Send a short safe 403 when feasible, otherwise reset. Source failure sends a safe 403 for that request and sends no upstream request.
- Resolve every credential for the origin before forwarding. Remove every client copy of managed headers and set one rendered value per rule on a separate upstream request. Strip hop-by-hop and Connection-nominated fields.
- Use one `RoundTrip`, never a redirect-following client. Return redirects unchanged. Check each subsequent H1 request and H2 stream independently.
- Immediately before forwarding, check live policy, credential revision, CA generation, and store health. Register forwarding atomically with generation revocation. Cancel stale work on changes. Already transmitted bytes cannot be recalled.

## F9. Public trust in containers

- Use the existing VM-bound control channels to distribute only public PEM, generation, and effective trust preference. Never accept a guest-selected host identity or provide source-resolution or signing RPCs.
- Rewrite only Docker `ContainerCreate`. Preserve unknown fields and existing port rewriting. Inspect the immutable image ID and create from that same ID.
- Read image roots in this order: `/etc/ssl/certs/ca-certificates.crt`, `/etc/pki/tls/certs/ca-bundle.crt`, `/etc/ssl/ca-bundle.pem`, `/etc/pki/tls/cacert.pem`, `/etc/ssl/cert.pem`. Resolve symlinks inside the image root without escape. Use pinned root-image Mozilla roots only when no candidate exists, not after a read or parsing failure.
- Append only this VM's CA. Mount a persistent per-container directory read-only at `/run/sbxr`, with `ca.pem` and `ca-bundle.pem`. Refuse conflicting mounts. Never change the image's trust store.
- Default injection is on. Only the request label `dev.sbxr.ca-trust=on|off` overrides the live default. Ignore image labels.
- Preserve every environment key supplied by request or image, including explicit empty values. Set absent `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `PIP_CERT`, `GIT_SSL_CAINFO`, `AWS_CA_BUNDLE`, and `CARGO_HTTP_CAINFO` to the bundle. Set absent `NODE_EXTRA_CA_CERTS` and `DENO_CERT` to `ca.pem`.
- Prepare trust before create. Record the returned container ID even without published ports. Reconcile ambiguous failures, restart, AutoRemove, prune, and missed events against real dockerd state. Remove bundles with containers.
- Keep mount directory paths stable during rotation and publish a coherent public generation. Existing processes may cache roots and need restart. Doctor reports injected and skipped variable names and reasons, never their values.

## F10. Builds, CLI, and audit

- Builds are unchanged. `ca export <host>` writes Mozilla roots plus that VM's public CA outside the build context. Document transient BuildKit secrets for Docker and Compose, and prebuilt local tags for Testcontainers clients without build-secret support.
- Never wrap build `runc`, alter build requests, or install the bundle in image layers. Document Java and embedded-root clients separately.
- Add `cred add|list|remove|test`, `ca rotate|export`, and `doctor --container`. Keep host selection, JSON output, and dry-run config edits consistent with existing commands. CLI and guest code never resolve secrets.
- Audit admitted/denied flows and credential injection/failure using bounded metadata, credential name, generation, and static reasons. Never log headers, URLs, bodies, argv, source output, or raw provider errors.
- Show credential failures in `egress denied`. Never suggest `egress allow --last` as a fix for source failure or authority mismatch.
- Credential recipients are trusted services that do not echo tokens, as approved in 0001 Q3. sbxr never places secrets in guest-visible objects, errors, or logs. Tests use non-echoing recipients and verify this boundary. Do not claim arbitrary hostile responses can be made safe by redaction.

## F11. Libraries

- Keep `github.com/ebitengine/purego v0.11.3` for macOS native calls. Add `github.com/godbus/dbus/v5 v5.2.4` for direct Secret Service access.
- Do not use `github.com/zalando/go-keyring v0.2.8`: its Linux adapter attempts unlocking and its macOS adapter invokes `security`.
- Use Go 1.27 `crypto/tls`, `crypto/x509`, and upstream `net/http.Transport`. Use `golang.org/x/net/http2.Server.ServeConn` from `golang.org/x/net v0.63.0` downstream, subject to the mandatory H2 wire gate.
- The coordinator raised `golang.org/x/net` from `v0.57.0` to `v0.63.0`, the latest release on 2026-11-29, because the downstream H2 server parses untrusted guest input. Later upgrades are central and repeat the parser gate. Check `golangci-lint linters` for every new module.

## F12. Gate: credentials and trust

- Real installed launchd/systemd daemons resolve every real source after restart without a preceding CLI read. Locked, approval-required, unavailable, missing, and timed-out stores fail without prompts. Test credential reads and CA create/read/migrate/delete. Missing providers or unexpected skips fail the required job.
- Real VM H1 and H2 requests receive the expected header only at the trusted upstream. Test replacement, multiple headers, keep-alive, multiplexing, mismatched and duplicate authorities, regular H2 Host, missing authority, redirects, trailers, upgrades, TLS failures, live reload, cache expiry, invalidation, and restart. Rejected requests never reach upstream with credentials.
- Two fresh VMs have different CAs. A container in one rejects a certificate from the other. Test both store directions, rotation, lost keys, crash recovery, lock degradation with unrelated passthrough, pending publication, and stale exported bundles.
- Real Docker, Compose, and Testcontainers test image-root selection, symlinks, fallback, environment precedence, label precedence, mount conflicts, cleanup, reboot, rotation, ryuk, and published ports.
- With cache disabled, both embedded and `docker-container` builders test curl, Node, and Python Requests. Passthrough works without a secret. A credential origin fails without the build secret and works with it. Layers, image config, and provenance contain no CA bundle.
- Scan guest-visible artifacts, logs, audit, and CLI output for test secrets and private keys. Preserve the full Stage 3 bypass gate and hermetic mirrors. Use real faults, no test doubles, no retries, and no silent skips. Run `mise run ci` before milestone completion.

Sources: `PROMPT.md:95-131,241-264`, `docs/decisions/0001-stage1-plan.md:83-91`, `docs/decisions/0006-stage3-contracts.md`, and the two Stage 4 investigation reports. Library and RFC links are in `reports/S4-synthesis.md`.

## F13. Coordinator decisions

- **Protocol profile:** approved as written in F7 and F8: exact ASCII DNS names and A-labels, HTTPS on port 443 only, origin-form HTTP/1.1, no regular `Host` field in HTTP/2, and no trailers, upgrades, or CONNECT. Targeted ECH is refused, including GREASE. The docs list these limits.
- **Linux backup exclusion:** the private CA directory gets a `CACHEDIR.TAG`. The supported tools are GNU tar with `--exclude-caches-all`, restic with `--exclude-caches`, borg with `--exclude-caches`, and rsync with the documented filter for the private CA directory. Real archive tests prove that each supported tool omits the key. A missing backup tool never blocks host VM creation. On macOS, sbxr sets and verifies the Time Machine exclusion before it writes the key, and creation fails if that is not possible.
- **macOS native backend:** use legacy keychain generic items through a killable private helper, with same-process interaction suppression and per-query UI-fail options as specified in F3. Qualify reads, owned CA create/read/delete, and migration in isolated hosted CI. Existing credential items require owner-managed authorization outside sbxr. No installer, upgrade hook, or runtime path requests approval or changes user-owned access controls.
- **macOS helper identity and distribution:** independently version and pin the final ad hoc signed helper artifact. Homebrew and release archives preserve its exact bytes across routine daemon upgrades and verify the installed artifact after packaging and relocation. Do not use paid signing, Developer ID, notarization, provisioning profiles, local certificate enrollment, or identifier-only trust. A helper identity change is an explicit owner-managed transition announced in the release notes (user decision, 2026-11-29). Retire vulnerable helpers rather than preserving access through them. An explicitly selected file credential source or file CA store is the recovery alternative, never an automatic fallback. Real installed-upgrade tests must pass after a cold daemon restart and removal of the old installation.
- **Dependencies:** `golang.org/x/net v0.63.0` (raised centrally), `purego v0.11.3`, and new `github.com/godbus/dbus/v5 v5.2.4`.
- **Limits:** source output and rendered value up to 16 KiB; 5 s deadlines for source resolution, TLS handshake, and request headers; command timeout up to 30 s; 8 source workers per host VM; 128 intercepted connections per host VM; 32 HTTP/2 streams per connection; 64 KiB request headers. Bodies stream with backpressure and have no size limit.
- **Pre-Stage-4 CA state:** one-time provisioning applies only to positively identified placeholder state and writes a durable marker. After that, a missing key always needs an explicit restore or rotation. A rotation of a stopped host VM stays pending until the guest acknowledges it at the next start.
- **Linux upstream trust:** load the physical host's system roots deliberately, without inheriting `SSL_CERT_FILE` or `SSL_CERT_DIR` from the daemon environment. Tests put their roots in the isolated test host's real trust store. Host VM CAs never enter upstream verification.
- **Image root extraction:** spike first with a never-started probe container. Adopt it only if real tests prove correct handling of image volumes, confined symlinks, bounded reads, and cleanup. Otherwise use a layer or snapshot reader.
