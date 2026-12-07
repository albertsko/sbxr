#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
[[ $(uname -s)/$(uname -m) == Linux/x86_64 ]]
[[ ${SHARD:?missing shard} == vm || $SHARD == docker ]]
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
export SBXR_KERNEL_DIR="$PWD/bin/guest-kernel/linux-amd64"
# The kernel producer is native Linux. libkrun uses its existing native Docker producer.
mise exec -- scripts/guest-kernel/build.sh amd64 "$SBXR_KERNEL_DIR"
mise run build
if [[ $SHARD == docker ]]; then
	mise exec -- go test -count=1 -timeout 20m -v ./e2e/docker
	exit 0
fi
mise exec -- go test -count=1 -timeout 20m -v ./e2e/vm ./e2e/network
