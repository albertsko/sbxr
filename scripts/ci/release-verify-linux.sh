#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' 'KERNEL=="kvm", GROUP="kvm", MODE="0666", OPTIONS+="static_node=kvm"' |
	sudo tee /etc/udev/rules.d/99-sbxr-kvm.rules >/dev/null
sudo udevadm control --reload-rules
sudo udevadm trigger --name-match=kvm
sudo udevadm settle
test -c /dev/kvm && test -r /dev/kvm && test -w /dev/kvm
sudo sysctl -w net.ipv4.ip_unprivileged_port_start=443
uid=$(id -u)
sudo loginctl enable-linger "$USER"
sudo systemctl start "user-runtime-dir@$uid.service" "user@$uid.service"
test -S "/run/user/$uid/bus"
export XDG_RUNTIME_DIR="/run/user/$uid"
export DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus"
sbxr-build release-check-candidate candidate
go -C e2e test ./internal/quickstart
mise run test:quickstart prepare
archive=$(basename candidate/*_linux_amd64.tar.gz)
sha=$(jq -er --arg name "$archive" '.archives[$name]' candidate/record.json)
mise run test:quickstart "candidate/$archive" "$sha"
