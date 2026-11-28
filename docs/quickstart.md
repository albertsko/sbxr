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

The command creates Docker context `sbxr-dev`. The first host VM also becomes `default_host`.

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
