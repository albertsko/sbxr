#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
[[ $(uname -s)/$(uname -m) == Linux/x86_64 ]]
[[ ${SHARD:?missing shard} == vm || $SHARD == docker || $SHARD == network || $SHARD == daemon ]]
printf '%s\n' 'KERNEL=="kvm", GROUP="kvm", MODE="0666", OPTIONS+="static_node=kvm"' |
	sudo tee /etc/udev/rules.d/99-sbxr-kvm.rules >/dev/null
sudo udevadm control --reload-rules
sudo udevadm trigger --name-match=kvm
sudo udevadm settle
[[ -c /dev/kvm && -r /dev/kvm && -w /dev/kvm ]] || {
	echo 'required KVM device is missing or inaccessible' >&2
	exit 1
}
sudo apt-get update
sudo apt-get install -y --no-install-recommends clang lld llvm bc bison flex gcc make \
	libelf-dev libssl-dev pkg-config xz-utils curl
if [[ $SHARD == daemon ]]; then
	sudo apt-get install -y --no-install-recommends dbus-user-session
	uid="$(id -u)"
	sudo systemctl start "user-runtime-dir@$uid.service"
	sudo systemctl start "user@$uid.service"
	export XDG_RUNTIME_DIR="/run/user/$uid"
	export DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"
	[[ -S $XDG_RUNTIME_DIR/bus ]]
	systemctl --user show-environment >/dev/null
fi
if [[ $SHARD == network ]]; then
	sudo apt-get install -y --no-install-recommends systemd-resolved iproute2
	sudo systemctl start systemd-resolved
	sudo ip link add sbxr-dns type dummy
	trap 'sudo sed -i "/# sbxr-e2e-dns$/d" /etc/hosts || true; sudo resolvectl revert sbxr-dns || true; sudo ip link delete sbxr-dns || true' EXIT
	export SBXR_DNS_TRAP="sbxr-trap-${RANDOM}-${RANDOM}.example.com"
	export SBXR_DNS_DOMAIN="sbxr-split-${RANDOM}-${RANDOM}.example.com"
	printf '192.0.2.250 %s # sbxr-e2e-dns\n' "$SBXR_DNS_TRAP" | sudo tee -a /etc/hosts >/dev/null
	sudo ip address add 192.0.2.53/32 dev sbxr-dns
	sudo ip address add 192.0.2.54/32 dev sbxr-dns
	sudo ip link set sbxr-dns up
	sudo resolvectl dns sbxr-dns 192.0.2.53:1053
	sudo resolvectl domain sbxr-dns '~sbxr-e2e.internal'
	sudo resolvectl default-route sbxr-dns no
	resolvectl status sbxr-dns
	export SBXR_DNS_LINK=sbxr-dns
fi
export SBXR_KERNEL_DIR="$PWD/candidate"
if [[ ! -f $SBXR_KERNEL_DIR/kernel ]]; then
	mise run guest-kernel:build amd64 candidate
fi
if [[ ! -f dist/libkrun/linux-amd64/SHA256SUMS ]]; then
	mise run libkrun:build
fi
SBXR_SKIP_VM_PAYLOAD=1 mise run build
payload=bin/libexec/sbxr
mkdir -p "$payload"
(cd dist/libkrun/linux-amd64 && shasum -a 256 -c SHA256SUMS)
tar -xzf dist/libkrun/linux-amd64/*.tar.gz -C "$payload" libkrun.so.1
cp "$SBXR_KERNEL_DIR/kernel" "$payload/kernel"
cp bin/guest/linux-amd64/initramfs.cpio "$payload/initramfs.cpio"
mise exec -- go test -count=1 -timeout 20m -v "./e2e/$SHARD"
