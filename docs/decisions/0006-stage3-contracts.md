# 0006: Stage 3 contracts (egress milestone)

Status: accepted. Stage 3 lanes build against these contracts. Contracts 0003 and 0004 still apply. Stage 3 replaces the interim egress of 0004 D6.

## E1. Precedence and verdicts

- For every flow that leaves a host VM, the daemon decides in this order: fixed denies, then deny rules, then allow rules, then deny everything else. A deny rule beats an allow rule, whether it matches by domain or by IP range.
- Fixed denies: every physical-host loopback address (`127.0.0.0/8`, `::1`, IPv4-mapped forms), every address of the physical host's loopback interface, the physical-host endpoints of ports that any host VM publishes (and their local aliases), and the host VM's own gateway address except for DNS on port 53. Fixed denies cannot be overridden by any rule.
- A domain rule is an exact name (`example.com`) or a wildcard (`*.example.com`, which matches subdomains at any depth and not the apex). Names are lowercased, IDNA-normalized to A-labels, and compared without a trailing dot. An IP rule is a single address or a CIDR range, IPv4 or IPv6.
- A domain rule matches a flow only if the flow has a verified name (E3). An IP rule matches the numeric destination.
- Verdicts are `allow` or `deny`, with a reason (`fixed_deny`, `deny_rule`, `allow_rule`, `default_deny`, `unclassified`, `udp_domain_only`, `config_closed`) and the matching rule text.

## E2. Resolver

- The network stack answers DNS on UDP and TCP port 53 for every destination address. The guest resolver address stays `10.200.0.1` and `fd00:5b58::1` (0003 C3).
- The resolver answers a name only when the policy allows that name, or when every address in the final answer falls in allowed IP ranges and none in denied ranges or fixed denies. It refuses other names with `REFUSED` and records each refusal in the audit log.
- It follows CNAME and DNAME chains and checks every name in the chain against deny rules. It removes the `ech` parameter from HTTPS and SVCB answers (and from `mandatory`), clears the AD bit on changed answers, and drops RRSIGs over changed RRsets.
- It records, per host VM, which addresses it served for which names. A binding lives for the minimum TTL of the chain, at least 0 and at most 1 hour. Bindings are flushed on policy change, on wake, and on daemon adoption.
- Upstreams come from the physical host's current DNS configuration: macOS `SCDynamicStore` (including scoped and supplemental resolvers), Linux `/etc/resolv.conf` (re-read on change). There is no fallback to public DNS. Upstream queries leave from the daemon, not through any host VM's stack.
- Optional `dns.upstreams` in `config.yaml` (a list of `IP:port`, live key, not allowed in `defaults:` or host files) replaces the physical-host DNS configuration for all host VMs. It serves users with a local resolver and lets hermetic tests use a real test DNS server on a non-loopback address. When it is unset, sbxr follows the physical host.
- Library: `github.com/miekg/dns v1.1.73` behind a small adapter inside the resolver package.

## E3. Classification

- TCP to port 443 or any port: the flow handler reads up to 16 KiB or 5 s from the guest, whichever comes first, and parses a TLS ClientHello (the SNI; with Encrypted Client Hello, the outer SNI) or an HTTP/1.x request line and `Host` header. Fragmented records are supported. A parse failure leaves the flow without a visible name.
- A visible name counts only if the resolver served the destination address for that name to this host VM and the binding is still alive. Otherwise the flow is `unclassified`. A visible but unbound name is never replaced by another cached name.
- Without a visible name, the name comes from the bindings for the destination address. If that address is bound to more than one name and the names do not all get the same verdict, the flow is `unclassified`. A flow with no visible name and no bound name is not `unclassified`: IP rules decide it, and without a matching IP rule it gets `default_deny` with name source `none`, so `allow --last` can propose the exact IP.
- An `unclassified` flow is allowed only by an IP rule (after fixed denies and deny rules).
- UDP other than DNS: only IP rules apply (`udp_domain_only` when only a domain rule would match), so QUIC to a domain falls back to TCP.
- Plain HTTP: every request on a kept-alive connection is checked again.

## E4. Enforcement

- Every guest flow passes one policy gate in the daemon immediately before the daemon dials the numeric destination the guest chose. The daemon never dials a name and never dials a different address.
- Denied plain HTTP gets `HTTP/1.1 403 Forbidden` with a short text body that names the host VM, the destination, the reason, and the command that would allow it (`sbxr egress allow <rule> --host <name>`). Denied TLS and other TCP get a TCP reset. Denied UDP is dropped.
- A policy change (live key) applies to new flows at once. Existing flows that the new policy denies are reset.
- When a host VM has no valid effective config, every flow is denied with `config_closed` and the resolver refuses everything.

## E5. Audit log

- One private NDJSON log per user at `<state>/audit/audit.log` (`0600` in a `0700` directory), rotated by size (default 16 MiB, 4 files). Records carry a monotonic ID used as a cursor, UTC time, host VM name, kind (`flow`, `dns`, later `credential`), protocol, original destination, verified or candidate name and its source (`sni`, `host`, `dns`, `none`), verdict, reason, rule, and policy generation. Names are sanitized and bounded. No request lines, headers, URLs, bodies, or secret values are ever written.
- Repeated identical denials within 1 s are counted in one record (`count`). Write failures and dropped records are recorded as explicit gaps.

## E6. CLI and API

- New JSON-RPC methods (`internal/proto/api`): `Egress.List` (effective rules with sources), `Egress.Allow`, `Egress.Deny`, `Egress.Remove` (each with `host`, `rule`, `dry_run`; writes the host VM file through the config repository and returns a diff), `Egress.Denied` (filters, cursor, `follow` streams NDJSON lines after the response, like `Host.Shell`), and `Egress.AllowLast` (allows the destination of the last denied flow of that host VM).
- `sbxr egress allow --last` refuses, with an explanation, when the last denial was a fixed deny, `config_closed`, or `unclassified` without a bound name. It proposes the narrowest rule: the verified name if one exists, otherwise the exact IP.
- CLI commands: `sbxr egress list|allow|deny|remove|denied [--follow]` with `--host`, `--json`, `--dry-run`.

## E7. Presets

- Built-in presets ship in the binary: `registries` (the default for a new host VM: exact registry and blob CDN domains of Docker Hub, GHCR, Quay, Google Artifact Registry and `gcr.io`, Amazon ECR Public, and `mcr.microsoft.com`), `npm`, `pypi`, and `goproxy`. Each lists exact domains only, no wildcards unless a registry needs them for blob CDNs (document each).
- A new host VM file includes `presets: [registries]`. The user can remove it.

## E8. Gate: bypass tests

The e2e suite proves, on real host VMs and with real servers on a non-loopback physical-host address, that each bypass from `PROMPT.md` Tests fails and is audited: direct IP, IPv6, DoH and DoT (including DoH to an IP without SNI), QUIC, SNI that differs from `Host`, vsock to CID 2, route changes by guest root, ports published by another host VM, ECH with a hard-coded config, SNI or `Host` naming an allowed domain toward an unrelated IP, and a guest root `listen()` or `--net=host` listener that must not appear on the physical host. Every bypass that reaches the network stack must be audited. vsock never reaches the network stack: libkrun refuses ports that sbxr did not map (implicit vsock is disabled), so the daemon cannot see the attempt. For vsock to CID 2 the test asserts only that every connection attempt fails. It also proves the golden path: a blocked connection is visible quickly, and `sbxr egress allow` makes it work without a restart.
