# Quickstart

This quickstart creates an isolated Docker host VM named `dev`.

## 1. Initialize sbxr

Install the `sbxr` binary, then run:

```sh
sbxr init
```

Check the physical host at any time:

```sh
sbxr doctor
```

## 2. Create a Docker host VM

```sh
sbxr host create dev
```

The command creates Docker context `sbxr-dev` and makes the first host VM `default_host`. A new host file includes the built-in `registries` preset, which allows exact registry and blob endpoints needed to pull container images. You can remove the preset from the host file.

## 3. Use the Docker context

Use the context for one command:

```sh
docker --context sbxr-dev run --rm hello-world
```

Or configure the current shell:

```sh
eval "$(sbxr env dev)"
docker run --rm hello-world
```

`sbxr` does not change Docker's current context.

The `hello-world` command requires that image in the configured mirror or the host VM's image cache.

## 4. Inspect the host VM

```sh
sbxr host status dev
sbxr config show --effective --host dev
```

`host status` includes lifecycle state, config status, published ports, resident VM process memory, and CA lifecycle status.

## 5. Publish a container port

Docker port publishing binds physical-host loopback only:

```sh
docker --context sbxr-dev run --rm -p 8080:80 nginx
```

In another terminal:

```sh
curl http://127.0.0.1:8080/
sbxr host status dev
```

## 6. Inspect and allow blocked egress

Destinations outside the effective allow rules are denied. Trigger a denial:

```sh
docker --context sbxr-dev run --rm curlimages/curl https://example.com/
```

Inspect the denial and preview the narrowest rule:

```sh
sbxr egress denied
sbxr egress allow --last --dry-run
```

Apply the rule without restarting the host VM, then retry:

```sh
sbxr egress allow --last
docker --context sbxr-dev run --rm curlimages/curl https://example.com/
```

Use `sbxr egress list` to inspect effective rules and their sources. Use `sbxr egress denied --follow` to stream denied events as NDJSON.

## 7. Add a credential reference

Store a test secret in a mode-0600 physical-host file:

```sh
install -m 0600 /dev/null "$HOME/.config/sbxr/example-token"
printf 'replace-me\n' >"$HOME/.config/sbxr/example-token"

sbxr cred add example \
  --domain api.example.com \
  --header Authorization \
  --template 'Bearer {{secret}}' \
  --file "$HOME/.config/sbxr/example-token"
sbxr cred test example
```

Add an egress allow rule for the same exact domain before using the credential. New containers receive this VM's public CA through `/run/sbxr`. See [Credentials and container trust](credentials.md) before using a real secret.

## 8. Clean up

```sh
sbxr host remove dev
```

In a script or CI job, avoid the prompt:

```sh
sbxr host remove dev --yes
```
