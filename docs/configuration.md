# Configure a VM

## Change settings while stopped

Choose disk capacity at creation with `sbxr add dev --from-registry ubuntu:26.04 --disk 32G`. You cannot change the image or disk capacity with `config`.

```sh
sbxr config dev --cpu 4 --mem 4G
sbxr config dev --autostart
sbxr config dev
```

CLI edits apply immediately and affect the next boot. Use `--autostart=false` to disable login startup. Keep the executable at a stable path for launchd or the systemd user manager.

To edit YAML, open `${XDG_CONFIG_HOME:-$HOME/.config}/sbxr/vms/dev.yaml`. Run `sbxr config dev` to check for pending changes, then `sbxr config dev --apply` to validate and apply them before making more CLI edits. A YAML file alone cannot create a VM.

## Control network access

```sh
sbxr config dev --egress allowlist --allow-domain api.github.com --allow-domain registry.npmjs.org
sbxr config dev -p 8080:80 -p 5353:53/udp
```

- `hostnames` (default) permits connections to IPs from recent DNS answers. `allowlist` restricts queries to exact allowed names. Other services sharing a permitted IP may also be reachable.
- `all` permits direct IP connections. `none` blocks outbound traffic and external DNS.
- `--dns` selects `auto`, `host`, `cloudflare`, or `quad9`. `--private-domain example.com` routes that suffix to host DNS without granting access.
- Published ports use `[address:]host-port:guest-port[/tcp|udp]`. The defaults are `127.0.0.1` and TCP.

Repeat a list flag in one command to replace the entire list. Clear lists with `--clear-allowed-domains`, `--clear-private-domains`, or `--clear-ports`.

## Connect a Docker client

For an image with a Docker daemon, enable the relay before boot. The relay does not install or start Docker.

```sh
sbxr config dev --docker
sbxr start dev
docker --host "$(sbxr config dev --json | jq -r .docker_host)" ps
```

Bind mounts refer to guest paths. `--docker=false` disables only the relay.

## Grant credentials

Only grant access to trusted VMs and destinations. HTTPS grants cover the whole VM. The destination receives the secret. Approve a host command locally while the VM is stopped:

```sh
sbxr cred add dev --host api.github.com --command "gh auth token"
sbxr cred ls dev
sbxr cred rm dev api.github.com
```

YAML alone cannot approve a provider. For an environment variable, use `--env API_TOKEN` instead of `--command` and supply the variable at manual start. Disable autostart first.

For SSH, use `sbxr start dev --ssh-agent` only when guest processes may request signatures from your agent. Forwarding lasts for that boot.
