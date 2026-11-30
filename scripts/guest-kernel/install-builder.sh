#!/usr/bin/env bash
set -euo pipefail

export DEBIAN_FRONTEND=noninteractive LC_ALL=C
sed -i -E 's/^Components: .*/Components: main universe/; s/ resolute-backports//g' /etc/apt/sources.list.d/ubuntu.sources
apt=(apt-get --snapshot 20261128T000000Z -o Acquire::Retries=3 -o Acquire::https::snapshot.ubuntu.com::CAInfo=/bootstrap/ca.pem -o APT::Update::Error-Mode=any)
"${apt[@]}" update
"${apt[@]}" install -y --no-install-recommends \
	bc bison build-essential clang cpio flex libelf-dev libssl-dev lld llvm \
	pkg-config python3 xz-utils zstd
dpkg-query -W -f='${binary:Package}=${Version}\n' >/usr/local/share/kernel-builder-packages
rm -rf /var/lib/apt/lists/*
