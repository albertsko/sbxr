#!/usr/bin/env bash
set -euo pipefail

export DEBIAN_FRONTEND=noninteractive
apt-get update --error-on=any
apt-get dist-upgrade -y
apt-get install -y --no-install-recommends ca-certificates curl systemd-sysv dbus

# https://docs.docker.com/engine/install/ubuntu/#install-using-the-apt-repository
install -m 0755 -d /etc/apt/keyrings
curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
chmod a+r /etc/apt/keyrings/docker.asc
# shellcheck source=/dev/null
source /etc/os-release
arch="$(dpkg --print-architecture)"
cat >/etc/apt/sources.list.d/docker.sources <<EOF
Types: deb
URIs: https://download.docker.com/linux/ubuntu
Suites: ${UBUNTU_CODENAME:-$VERSION_CODENAME}
Components: stable
Architectures: $arch
Signed-By: /etc/apt/keyrings/docker.asc
EOF

apt-get update --error-on=any
apt-get install -y --no-install-recommends \
	docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
systemctl --root=/ enable containerd.service docker.service
rm -rf /var/lib/apt/lists/*

# Each installed VM must initialize its own machine ID.
truncate -s 0 /etc/machine-id
mkdir -p /var/lib/dbus
ln -sf /etc/machine-id /var/lib/dbus/machine-id

cd /
dpkg-query -W -f='${db:Status-Status}\t${Package}\t${Architecture}\t${Version}\t${source:Package}\t${source:Version}\n' |
	awk -F '\t' '$1 == "installed" {print $2 "\t" $3 "\t" $4 "\t" $5 "\t" $6}' |
	LC_ALL=C sort >usr/share/sbxr-sources.tsv
cut -f1-3 usr/share/sbxr-sources.tsv >usr/share/sbxr-packages.tsv

# Preserve the actual copyright texts, including shared documentation and license targets.
notices=(usr/share/common-licenses)
while IFS=$'\t' read -r package _; do
	path="usr/share/doc/$package/copyright"
	if [[ ! -s $path ]]; then
		printf 'missing\t-\n'
		continue
	fi
	notices+=("$path")
	hash="$(sha256sum "$path")"
	printf '%s\t%s\n' "$path" "${hash%% *}"
done <usr/share/sbxr-packages.tsv >usr/share/sbxr-notices.tsv
tar --dereference --hard-dereference -czf usr/share/sbxr-notices.tar.gz "${notices[@]}"
