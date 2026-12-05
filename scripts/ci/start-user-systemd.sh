#!/usr/bin/env bash
set -euo pipefail

uid="$(id -u)"
runtime_dir="/run/user/$uid"
sudo loginctl enable-linger "$USER"
sudo systemctl start "user-runtime-dir@$uid.service"
sudo systemctl start "user@$uid.service"
test -d "$runtime_dir"
test -S "$runtime_dir/bus"
{
	printf 'XDG_RUNTIME_DIR=%s\n' "$runtime_dir"
	printf 'DBUS_SESSION_BUS_ADDRESS=unix:path=%s/bus\n' "$runtime_dir"
} >>"$GITHUB_ENV"
