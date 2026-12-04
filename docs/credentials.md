# Credentials and container trust

`sbxr` injects configured request headers only for an exact HTTPS origin. The secret stays in the physical-host daemon. Config files, the CLI, the guest, Docker metadata, audit events, and error messages contain only source references and bounded metadata.

## Add a credential

Each rule needs a name, exact domain, managed header, template containing `{secret}` exactly once, and one source.

Write the marker with single braces. sbxr replaces `{secret}` and keeps every other character, so `Bearer {{secret}}` sends `Bearer {<token>}`. `cred add` rejects that form, and `config validate` and `config status` warn about rules that already use it. Re-add such a rule with `{secret}`.

Use a mode-0600 file:

```sh
install -m 0600 /dev/null "$HOME/.config/sbxr/example-token"
read -r secret
printf '%s\n' "$secret" >"$HOME/.config/sbxr/example-token"
unset secret

sbxr cred add example \
  --domain api.example.com \
  --header Authorization \
  --template 'Bearer {secret}' \
  --file "$HOME/.config/sbxr/example-token"
```

Use a noninteractive command. Repeat `--command-arg` for each argv element. `sbxr` resolves argv element zero to an absolute physical-host path:

```sh
sbxr cred add example \
  --domain api.example.com \
  --header Authorization \
  --template 'Bearer {secret}' \
  --command-arg /opt/example/bin/credential-read \
  --command-arg=--non-interactive \
  --command-arg services/example \
  --command-timeout 5s
```

On macOS, use an existing generic-password item in one explicitly selected legacy keychain:

```sh
sbxr cred add example \
  --source keychain \
  --domain api.example.com \
  --header Authorization \
  --template 'Bearer {secret}' \
  --keychain "$HOME/Library/Keychains/login.keychain-db" \
  --keychain-service dev.example.api \
  --keychain-account "$USER"
```

The command shows the actual installed helper path and this notice:

> This source reads an existing generic-password item. The item must already allow the installed sbxr keychain helper. sbxr will not open an approval dialog or change the item's access rules. If access is denied, manage a narrow grant outside sbxr or choose a file source.

`sbxr` saves only the service, account, and selected keychain reference. It verifies the reference through the daemon without caching or printing the value. Failed verification says `Saved, not verified`. Create and manage any narrow item authorization outside `sbxr`, or use a mode-0600 file source. `sbxr` never opens Keychain Access, asks for a keychain password, changes an ACL or partition list, or falls back to `/usr/bin/security`.

The installed helper is the byte-pinned artifact at `libexec/sbxr/sbxr-keychain-helper` relative to the trusted installation. Homebrew and release archives carry identical final helper bytes across routine `sbxr` upgrades. `sbxr` verifies the helper path, ownership, version, protocol, and digest before every launch. Every parent directory of the helper must be a real directory, owned by root or by the owner of the installed `sbxr` executable, and not writable by others. A parent may be writable by its group only when the group is the macOS `admin` group and the directory has no ACL. The standard Homebrew `Cellar` (mode `0775`, group `admin`) is such a directory. `sbxr` does not inspect ACLs on other parents, so never grant write access to the installation path through an ACL. A helper identity change can require explicit item-owner authorization outside `sbxr`; affected requests fail closed until access is restored.

Set `--ttl 0` to disable caching or a positive duration such as `--ttl 10m`. Omitting `--ttl` uses the default. Preview config changes with `--dry-run`.

## Inspect, test, and remove

```sh
sbxr cred list
sbxr cred test example
sbxr cred remove example --dry-run
sbxr cred remove example
```

`cred list` never resolves a source. `cred test` bypasses the cache and prints success, the source kind, the header name, and the header value with the secret replaced by `<secret>`, for example `Bearer <secret>`. Keychain failures use static safe reasons and never include provider output or secret values.

## Protocol limits

Credential injection has this initial fail-closed profile:

- The domain is an exact ASCII DNS name or A-label. Wildcard credential domains are not supported.
- The connection is TCP TLS to port 443 with visible, resolver-bound SNI. DNS fallback, IP-only admission, plaintext, UDP, and hidden ECH identity never authorize injection.
- Targeted ECH, including GREASE, is denied.
- HTTP/1.1 requests must use origin-form with one unambiguous `Host`.
- HTTP/2 requests must use HTTPS with one matching `:authority` and no regular `Host` field.
- CONNECT, extended CONNECT, upgrades, WebSocket, request trailers, ambiguous framing, userinfo, malformed ports, and duplicate authorities are denied.
- Redirects are returned unchanged. `sbxr` never follows a redirect while holding a credential.
- A recipient is trusted not to echo credentials. `sbxr` cannot make an arbitrary hostile response safe through redaction.

Limits are 16 KiB for source output and rendered values, 5 seconds for source resolution, TLS handshake, and request headers, and 30 seconds maximum for command sources. Each host VM allows 8 source workers, 128 intercepted connections, 32 HTTP/2 streams per connection, and 64 KiB request headers. Request and response bodies stream with backpressure.

## CA lifecycle and status

Each host VM owns a distinct CA. The private key stays in the selected physical-host store. The physical host never trusts the VM CA.

```sh
sbxr host status dev
sbxr ca rotate dev
sbxr ca export dev --output "$HOME/.cache/sbxr-dev-build-roots.pem"
```

Status reports active and desired stores, public and guest-published generations, fingerprint, phase, reason, and a safe fix. Store migration runs at the next host start. Rotation remains pending until the guest durably publishes the new public generation. Existing containers listed by `ca rotate` need restart because processes can cache roots.

On Linux, upstream TLS verification deliberately loads physical-host system roots and ignores daemon `SSL_CERT_FILE` and `SSL_CERT_DIR` overrides. VM CAs never enter upstream verification.

## Container trust

New containers receive a read-only `/run/sbxr` mount containing `ca.pem` and `ca-bundle.pem`. `sbxr` preserves request and image environment variables. It sets only absent supported trust variables. Inspect the result without exposing values:

```sh
sbxr doctor --container CONTAINER_ID --host dev
```

Bundle variables are `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `PIP_CERT`, `GIT_SSL_CAINFO`, `AWS_CA_BUNDLE`, and `CARGO_HTTP_CAINFO`. Additive variables are `NODE_EXTRA_CA_CERTS` and `DENO_CERT`.

Java and clients with embedded or custom trust stores do not automatically use these files. Configure custom clients to read `/run/sbxr/ca.pem` or `/run/sbxr/ca-bundle.pem` without copying the files into the image.

For Java, make a writable runtime copy of the default keystore, then add the public VM CA:

```sh
cp "$JAVA_HOME/lib/security/cacerts" /tmp/sbxr-cacerts
keytool -importcert -noprompt -storepass changeit \
  -alias sbxr -file /run/sbxr/ca.pem -keystore /tmp/sbxr-cacerts
export JAVA_TOOL_OPTIONS="-Djavax.net.ssl.trustStore=/tmp/sbxr-cacerts -Djavax.net.ssl.trustStorePassword=changeit"
```

Recreate the runtime keystore after CA rotation.

## BuildKit builds

Build steps do not receive the container trust mount or variables automatically. Export the public bundle outside the build context and mount it as a transient BuildKit secret:

```sh
sbxr ca export dev --output "$HOME/.cache/sbxr-dev-build-roots.pem"
docker --context sbxr-dev build \
  --secret id=sbxr-ca,src="$HOME/.cache/sbxr-dev-build-roots.pem" \
  .
```

Example Dockerfile:

```dockerfile
# syntax=docker/dockerfile:1
RUN --mount=type=secret,id=sbxr-ca \
    SSL_CERT_FILE=/run/secrets/sbxr-ca \
    curl --fail https://api.example.com/
```

Compose:

```yaml
services:
  app:
    build:
      context: .
      secrets:
        - sbxr-ca

secrets:
  sbxr-ca:
    file: ${HOME}/.cache/sbxr-dev-build-roots.pem
```

Testcontainers clients without build-secret support must build the image first with the Docker CLI and then use the resulting local tag. Never copy the bundle into a build layer or build context.
