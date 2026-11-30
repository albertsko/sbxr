#!/usr/bin/env bash
set -euo pipefail

export DEBIAN_FRONTEND=noninteractive LC_ALL=C
sed -i -E 's/^Components: .*/Components: main universe/; s/ resolute-backports//g' /etc/apt/sources.list.d/ubuntu.sources
apt=(apt-get --snapshot 20261128T000000Z -o Acquire::Retries=3 -o Acquire::https::snapshot.ubuntu.com::CAInfo=/bootstrap/ca.pem -o APT::Update::Error-Mode=any)
"${apt[@]}" update
"${apt[@]}" install -y --no-install-recommends \
	bc=1.07.1-4build1 bison=2:3.8.2+dfsg-1ubuntu0.26.04.1 build-essential=12.12ubuntu2.26.04.2 \
	clang=1:21.1.6-71 clang-21=1:21.1.8-6ubuntu1 cpio=2.15+dfsg-2.1ubuntu0.1 flex=2.6.4-8.2build2 \
	libelf-dev=0.194-4 libssl-dev=3.5.5-1ubuntu3.7 lld=1:21.1.6-71 lld-21=1:21.1.8-6ubuntu1 \
	llvm=1:21.1.6-71 llvm-21=1:21.1.8-6ubuntu1 make=4.4.1-3 pkg-config=2.5.1-4 \
	python3=3.14.3-0ubuntu2 xz-utils=5.8.3-1ubuntu0.1 zstd=1.5.7+dfsg-3
dpkg-query -W -f='${binary:Package}=${Version}\n' >/usr/local/share/kernel-builder-packages
rm -rf /var/lib/apt/lists/*
