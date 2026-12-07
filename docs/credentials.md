# VM credentials and HTTPS trust

sbxr keeps secret values on the host and inserts a configured HTTP header into
matching HTTPS requests. All software in a VM can use that VM's configured
credentials. There are no per-container grants. Configure only credentials that
all software in that VM may use.

## Store a secret and add a rule

Use standard input to set a secret. The following example reads a value from a
private file. Substitute your own file and VM name. No secret value belongs in a
command argument, VM configuration, or image.

```console
sbxr secret set api-token < /path/to/private/token
sbxr secret ls
sbxr secret ls --json
sbxr vm stop dev
sbxr vm cred add dev --host api.example.com --secret api-token
sbxr vm cred ls dev --json
sbxr vm start dev
```

A rule defaults to header `Authorization` and template `Bearer {secret}`. To use
a different header, supply both options explicitly:

```console
sbxr vm stop dev
sbxr vm cred rm dev api.example.com
sbxr vm cred add dev --host api.example.com --secret api-token --header X-API-Key --template '{secret}'
sbxr vm start dev
```

The template must contain `{secret}` exactly once. Hosts are exact lowercase DNS
names, not wildcard patterns. Secret names match `[a-z0-9][a-z0-9_-]{0,62}`.
Values must contain 1 to 16384 bytes and no control bytes. `secret set` removes
one final LF or CRLF from standard input. It accepts no command source.

Rule edits require a stopped VM and take effect at the next start. To remove a
rule, stop the VM, run `sbxr vm cred rm dev api.example.com`, then start it again.
The CLI rejects rule edits while the VM runs.

## Replace or remove a value

```console
sbxr secret set api-token < /path/to/private/replacement
sbxr secret rm api-token
```

The host reads the current secret on every intercepted request, including new
requests on an existing HTTP/2 session. A VM restart is unnecessary for secret
changes. A missing, invalid, unreadable, or unsafe secret causes a safe HTTP 502
response. The host does not reuse an old value or print rendered header values.
Removing a secret does not remove rules that refer to its name.

On macOS, sbxr uses the installed signed v2 Keychain helper. Values live in
Keychain, while a private names index supports `secret ls`. Replacement deletes
the old item before creating the new one. Requests during this gap can fail with 502. A failed create does not restore the old value. A crash between a Keychain
mutation and index persistence can leave the names index stale. The v2 helper
cannot discover unlisted items. Repeat `set` or `rm` with the same name to repair
the index.

On Linux, values live in `<state>/secrets/<name>`, normally
`$XDG_STATE_HOME/sbxr/secrets/<name>` or `~/.local/state/sbxr/secrets/<name>`.
The directory must have mode `0700`, files must have mode `0600`, and both must
belong to the current user. sbxr refuses symlinks and unsafe owners or modes.
Writes use atomic replacement. There is no D-Bus Secret Service dependency.

## Which requests receive credentials

The VM must first receive an unexpired DNS answer for the configured name from
sbxr's resolver. The DNS name and destination IP must match that grant, even in
`all` egress mode. Another hostname sharing the IP, a CNAME target alone, or a
literal IP does not authorize the configured credential.

The TLS SNI and HTTP Host (HTTP/2 `:authority`) must match the configured name.
Host comparison is strict: case changes, a trailing dot, and an explicit `:443`
suffix do not match the stored lowercase name.
The host checks each request, including requests on reused HTTP/2 connections.
A changed authority or redirect cannot carry the injected value to another
name. sbxr verifies the upstream server's public certificate before forwarding
credentials and replaces the configured request header with the rendered value.

ECH-bearing ClientHello messages and traffic outside the interception contract
use the raw path subject to the normal egress policy. Raw traffic receives no
injected credential. Applications with private trust stores may reject the
interception certificate. sbxr does not guarantee interception for those apps.
`GODEBUG=http2debug=1` or `GODEBUG=http2debug=2` enables HTTP/2 logging: credential-enabled starts
are refused when HTTP/2 debug logging is enabled, to prevent header disclosure.

## Guest trust lasts for one boot

Each credential-enabled boot creates a fresh ECDSA P-256 CA in host memory.
Leaf certificates have 24-hour validity. sbxr does not persist the CA private key
or write CA material to `disk.raw`. Public trust files are delivered through a
read-only tmpfs mount at `/run/sbxr` with file mode `0444`:

- `/run/sbxr/ca.pem` contains the public boot CA.
- `/run/sbxr/ca-bundle.pem` contains the image's original public roots plus the
  boot CA. Images without a bundle use the bundled Mozilla public roots.

Initial workloads and `vm exec`, including exec after the workload exits and
exec in images without an entrypoint, receive the same boot CA and effective
trust environment. Existing image values for these variables are replaced:

| Variable              | Effective path            |
| --------------------- | ------------------------- |
| `SSL_CERT_FILE`       | `/run/sbxr/ca-bundle.pem` |
| `REQUESTS_CA_BUNDLE`  | `/run/sbxr/ca-bundle.pem` |
| `CURL_CA_BUNDLE`      | `/run/sbxr/ca-bundle.pem` |
| `GIT_SSL_CAINFO`      | `/run/sbxr/ca-bundle.pem` |
| `PIP_CERT`            | `/run/sbxr/ca-bundle.pem` |
| `AWS_CA_BUNDLE`       | `/run/sbxr/ca-bundle.pem` |
| `CARGO_HTTP_CAINFO`   | `/run/sbxr/ca-bundle.pem` |
| `DENO_CERT`           | `/run/sbxr/ca-bundle.pem` |
| `NODE_EXTRA_CA_CERTS` | `/run/sbxr/ca.pem`        |

The image's default CA paths retain their original contents. Applications must
honor the trust environment or use the supplied bundle explicitly. Stopping the
VM removes the boot trust. Starting it again creates a new CA.

## Nested Docker requires opt-in

sbxr does not rewrite Docker API requests or inject trust into nested images.
A nested image with ordinary public roots cannot verify the VM interception CA
unless you explicitly share the public trust mount and select its bundle:

```console
docker run --rm -v /run/sbxr:/run/sbxr:ro -e SSL_CERT_FILE=/run/sbxr/ca-bundle.pem IMAGE COMMAND
```

Run this Docker command against the VM's Docker relay. The bind source is the
VM's `/run/sbxr`. An application must honor `SSL_CERT_FILE`, or you must configure
its trust store explicitly. The opt-in grants trust, not a separate credential
permission. All nested containers remain within the VM's credential boundary.

## Implementation references

- [CLI and rule defaults](../cmd/sbxr/credential.go)
- [Secret input validation](../cmd/sbxr/secret.go)
- [macOS storage and names index](../internal/host/secrets/store_darwin.go)
- [Linux storage](../internal/host/secrets/store_linux.go)
- [Per-request interception](../internal/host/network/credentials_http.go)
- [Per-boot CA and leaf lifetime](../internal/host/network/ca.go)
- [Guest trust and environment](../internal/guest/workload/trust.go)
- [Image and refresh integration tests](../e2e/network/credentials_images_test.go)
- [Nested Docker integration test](../e2e/docker/credentials_test.go)
