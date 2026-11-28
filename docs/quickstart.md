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

Stage 2 refuses DNS. If the image is not already cached in the host VM, preconfigure a registry mirror on a non-loopback physical-host IP and allow that IP:

```sh
config_dir="$(sbxr config path)"
mkdir -p "$config_dir/hosts"
cat >"$config_dir/hosts/dev.yaml" <<'EOF'
version: 1
registry_mirrors:
  - http://192.0.2.10:5000
egress:
  allow:
    - 192.0.2.10/32
EOF
```

Replace the example IP and port with a reachable mirror that contains the images used below. An HTTP mirror requires an IP literal and explicit port. HTTPS mirrors are also supported.

Create the host VM:

```sh
sbxr host create dev
```

The command preserves a valid preexisting host file, creates Docker context `sbxr-dev`, and makes the first host VM `default_host`.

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

`host status` includes lifecycle state, config status, published ports, and resident VM process memory.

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

## 6. Egress policy (Stage 3)

Stage 2 denies DNS-based outbound access. The complete golden path continues in Stage 3:

```sh
# Stage 3, not available in the Stage 2 CLI:
sbxr egress denied
sbxr egress allow --last
```

Stage 2 tests that need outbound image access use an explicitly configured registry mirror IP and a matching `egress.allow` IP range.

## 7. Clean up

```sh
sbxr host remove dev
```

In a script or CI job, avoid the prompt:

```sh
sbxr host remove dev --yes
```
