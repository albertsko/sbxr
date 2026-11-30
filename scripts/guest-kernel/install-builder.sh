#!/usr/bin/env bash
set -euo pipefail

umask 022
export DEBIAN_FRONTEND=noninteractive LANG=C LC_ALL=C TZ=UTC SOURCE_DATE_EPOCH=0
export PYTHONHASHSEED=0 PERL_HASH_SEED=0 PERL_PERTURB_KEYS=0
snapshot=20261128T000000Z
arch=$(dpkg --print-architecture)
address=$(mktemp)
args=(-arch "$arch" -cache /relay/index -snapshot "$snapshot" -address-file "$address")
[[ ! -e /relay/block-snapshot-pool ]] || args+=(-block-snapshot-pool)
SSL_CERT_FILE=/bootstrap/ca.pem /relay/apt-mirror "${args[@]}" &
pid=$!
trap 'kill "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; rm -f "$address"' EXIT
for _ in {1..100}; do
	[[ ! -s $address ]] || break
	kill -0 "$pid"
	sleep 0.1
done
[[ -s $address ]]
proxy="http://$(cat "$address")"

apt_snapshot() {
	local host=localhost uri="http://127.0.0.1:18765/ubuntu/@SNAPSHOTID@/"
	[[ $1 != update ]] || host=127.0.0.1
	# Coalesce ordinary and dated metadata on update, but prefer the dated index on install.
	sed -E -e 's/^Components: .*/Components: main universe/; s/ resolute-backports//g' \
		-e "s|^URIs: .*|URIs: http://$host:18765/ubuntu/$snapshot/\nSnapshot: yes|" \
		/etc/apt/sources.list.d/ubuntu.sources >/tmp/kernel-relay.sources
	no_proxy='' NO_PROXY='' apt-get -o Dir::Etc::sourcelist=/tmp/kernel-relay.sources -o Dir::Etc::sourceparts=- \
		-o "Acquire::Snapshots::URI::Host::$host=$uri" -o "Acquire::Snapshots::URI::Override::Origin::Ubuntu=$uri" \
		-o "Acquire::http::Proxy::127.0.0.1=$proxy" -o "Acquire::http::Proxy::localhost=$proxy" -o Acquire::http::Timeout=600 \
		-o Acquire::Retries=8 -o APT::Update::Error-Mode=any -o APT::Get::Always-Include-Phased-Updates=true \
		--snapshot "$snapshot" "$@"
	kill -0 "$pid"
}

apt_snapshot update
apt_snapshot install -y --no-install-recommends \
	bc=1.07.1-4build1 bison=2:3.8.2+dfsg-1ubuntu0.26.04.1 build-essential=12.12ubuntu2.26.04.2 \
	clang=1:21.1.6-71 clang-21=1:21.1.8-6ubuntu1 cpio=2.15+dfsg-2.1ubuntu0.1 flex=2.6.4-8.2build2 \
	libelf-dev=0.194-4 libssl-dev=3.5.5-1ubuntu3.7 lld=1:21.1.6-71 lld-21=1:21.1.8-6ubuntu1 \
	llvm=1:21.1.6-71 llvm-21=1:21.1.8-6ubuntu1 make=4.4.1-3 pkg-config=2.5.1-4 \
	python3=3.14.3-0ubuntu2 xz-utils=5.8.3-1ubuntu0.1 zstd=1.5.7+dfsg-3
dpkg-query -W -f='${binary:Package}=${Version}\n' | sort >/usr/local/share/kernel-builder-packages
install -d -m 1777 /build

# Package scripts record transaction times, inode numbers and temporary file names.
rm -rf /var/lib/apt/lists/* /var/cache/apt/* /var/cache/debconf/*-old /var/lib/dpkg/*-old \
	/var/cache/ldconfig/aux-cache /var/lib/apt/periodic/* /var/lib/systemd/random-seed
find /var/log -type f -delete
find /usr -type f \( -name '*.pyc' -o -name '*.pyo' \) -delete
ldconfig -i -X
rm -f /var/cache/ldconfig/aux-cache
rm -f /var/lib/dbus/machine-id
: >/etc/machine-id
rm -rf /tmp/* /var/tmp/*
