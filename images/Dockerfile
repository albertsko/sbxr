# check=skip=InvalidDefaultArgInFrom
# Built by tasks/image/build, which passes every pin from mise.toml as a build argument.
# The task also sets BUILDKIT_SYNTAX to the pinned Dockerfile frontend.

ARG UBUNTU_IMAGE

# The relay uses this bundle to verify upstream TLS before the image has ca-certificates.
# It is mounted into apt steps and never copied into an output.
FROM scratch AS bootstrap
ARG CA_BUNDLE_URL
ARG CA_BUNDLE_SHA256
ADD --chmod=0644 --checksum=sha256:${CA_BUNDLE_SHA256} ${CA_BUNDLE_URL} /ca.pem
COPY <<'SH' /apt.sh
set -eu
tmp=$(mktemp -d)
block=
if [ -f /run/sbxr-relay/block-snapshot-pool ]; then block=-block-snapshot-pool; fi
SSL_CERT_FILE=/run/sbxr-bootstrap/ca.pem /run/sbxr-relay/apt-mirror \
    -snapshot "$UBUNTU_SNAPSHOT" -arch "$(dpkg --print-architecture)" \
    -cache "${APT_MIRROR_CACHE:-$tmp/cache}" -address-file "$tmp/address" $block &
pid=$!
trap 'kill "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; rm -rf "$tmp"' EXIT

# Keep apt list names stable while concurrent BuildKit steps listen on separate ports.
for _ in $(seq 1 100); do
    [ ! -s "$tmp/address" ] || break
    kill -0 "$pid" || exit 1
    sleep 0.1
done
if [ ! -s "$tmp/address" ]; then echo "apt relay did not publish its address" >&2; exit 1; fi
proxy="http://$(cat "$tmp/address")"

# apt update queues both the ordinary URI and the snapshot URI. Coalesce them to fetch each index once.
# For install/download, give the shadowed ordinary URI a distinct name so apt selects the snapshot index.
host=localhost
if [ "$1" = update ]; then host=127.0.0.1; fi
sed "s|^URIs: .*|URIs: http://$host:18765/ubuntu/$UBUNTU_SNAPSHOT/\nSnapshot: yes|" \
    /etc/apt/sources.list.d/ubuntu.sources >"$tmp/relay.sources"
uri='http://127.0.0.1:18765/ubuntu/@SNAPSHOTID@/'
# A builder's no_proxy often includes loopback and overrides even apt's host-specific proxy.
no_proxy='' NO_PROXY='' apt-get -o Dir::Etc::sourcelist="$tmp/relay.sources" -o Dir::Etc::sourceparts=- \
    -o Acquire::Snapshots::URI::Host::"$host"="$uri" \
    -o Acquire::Snapshots::URI::Override::Origin::Ubuntu="$uri" \
    -o Acquire::http::Proxy::127.0.0.1="$proxy" -o Acquire::http::Proxy::localhost="$proxy" \
    -o Acquire::http::Timeout=600 \
    -o Acquire::Retries=8 -o APT::Update::Error-Mode=any \
    -o APT::Get::Always-Include-Phased-Updates=true --snapshot "$UBUNTU_SNAPSHOT" "$@"
SH

FROM scratch AS docker-debs
ARG TARGETARCH
ARG DOCKER_CE_VERSION
ARG DOCKER_CE_SHA256
ARG DOCKER_CE_CLI_VERSION
ARG DOCKER_CE_CLI_SHA256
ARG CONTAINERD_IO_VERSION
ARG CONTAINERD_IO_SHA256
ARG DOCKER_BUILDX_PLUGIN_VERSION
ARG DOCKER_BUILDX_PLUGIN_SHA256
ARG DOCKER_COMPOSE_PLUGIN_VERSION
ARG DOCKER_COMPOSE_PLUGIN_SHA256
ADD --chmod=0644 --checksum=sha256:${DOCKER_CE_SHA256} https://download.docker.com/linux/ubuntu/dists/resolute/pool/stable/${TARGETARCH}/docker-ce_${DOCKER_CE_VERSION}_${TARGETARCH}.deb /docker-ce.deb
ADD --chmod=0644 --checksum=sha256:${DOCKER_CE_CLI_SHA256} https://download.docker.com/linux/ubuntu/dists/resolute/pool/stable/${TARGETARCH}/docker-ce-cli_${DOCKER_CE_CLI_VERSION}_${TARGETARCH}.deb /docker-ce-cli.deb
ADD --chmod=0644 --checksum=sha256:${CONTAINERD_IO_SHA256} https://download.docker.com/linux/ubuntu/dists/resolute/pool/stable/${TARGETARCH}/containerd.io_${CONTAINERD_IO_VERSION}_${TARGETARCH}.deb /containerd.io.deb
ADD --chmod=0644 --checksum=sha256:${DOCKER_BUILDX_PLUGIN_SHA256} https://download.docker.com/linux/ubuntu/dists/resolute/pool/stable/${TARGETARCH}/docker-buildx-plugin_${DOCKER_BUILDX_PLUGIN_VERSION}_${TARGETARCH}.deb /docker-buildx-plugin.deb
ADD --chmod=0644 --checksum=sha256:${DOCKER_COMPOSE_PLUGIN_SHA256} https://download.docker.com/linux/ubuntu/dists/resolute/pool/stable/${TARGETARCH}/docker-compose-plugin_${DOCKER_COMPOSE_PLUGIN_VERSION}_${TARGETARCH}.deb /docker-compose-plugin.deb

FROM ${UBUNTU_IMAGE} AS base
ARG UBUNTU_SNAPSHOT
ARG SOURCE_DATE_EPOCH
ENV DEBIAN_FRONTEND=noninteractive \
    LC_ALL=C.UTF-8 \
    PERL_HASH_SEED=0 \
    PERL_PERTURB_KEYS=0
# Keep both the relay's raw metadata and apt's verified lists out of the rootfs layers.
FROM base AS apt-indexes
RUN --mount=type=bind,from=bootstrap,target=/run/sbxr-bootstrap \
    --mount=type=bind,from=relay,target=/run/sbxr-relay \
    --mount=type=bind,from=relay,source=/index,target=/run/sbxr-cache,rw <<EOF
set -eux
APT_MIRROR_CACHE=/run/sbxr-cache sh /run/sbxr-bootstrap/apt.sh update
mkdir /index-delta
cd /run/sbxr-cache
find dists -type f -exec sh -ec '
    for f do
        if [ ! -f "/run/sbxr-relay/index/$f" ]; then cp --parents "$f" /index-delta/; fi
    done
' sh {} +
EOF

FROM scratch AS index-cache
COPY --from=apt-indexes /index-delta/ /

# Build-only tools. Nothing from this stage reaches the root image.
FROM base AS tools
ARG UBUNTU_SNAPSHOT
ARG E2FSPROGS_VERSION
RUN --mount=type=bind,from=bootstrap,target=/run/sbxr-bootstrap \
    --mount=type=bind,from=relay,target=/run/sbxr-relay \
    --mount=type=bind,from=apt-indexes,source=/var/lib/apt/lists,target=/var/lib/apt/lists,rw <<EOF
set -eux
sh /run/sbxr-bootstrap/apt.sh install -y --no-install-recommends \
    "e2fsprogs=$E2FSPROGS_VERSION" libarchive13t64 busybox-static
# mke2fs loads libarchive with dlopen, so a missing library only shows up as a failed tar import.
test -e "/usr/lib/$(uname -m)-linux-gnu/libarchive.so.13"
EOF
COPY --from=build-tools /sbxr-build /usr/local/bin/sbxr-build

FROM base AS rootfs
ARG UBUNTU_SNAPSHOT
ARG KERNEL_RELEASE
ARG DOCKER_CE_VERSION
ARG DOCKER_CE_CLI_VERSION
ARG CONTAINERD_IO_VERSION
ARG DOCKER_BUILDX_PLUGIN_VERSION
ARG DOCKER_COMPOSE_PLUGIN_VERSION
RUN --mount=type=bind,from=bootstrap,target=/run/sbxr-bootstrap \
    --mount=type=bind,from=relay,target=/run/sbxr-relay \
    --mount=type=bind,from=apt-indexes,source=/var/lib/apt/lists,target=/var/lib/apt/lists,rw \
    --mount=type=bind,from=docker-debs,target=/run/sbxr-debs <<EOF
set -eux
arch=$(dpkg --print-architecture)

check_deb() {
    deb=/run/sbxr-debs/$1.deb
    test "$(dpkg-deb -f "$deb" Package)" = "$1"
    test "$(dpkg-deb -f "$deb" Version | sed 's/^[0-9]*://')" = "$2"
    test "$(dpkg-deb -f "$deb" Architecture)" = "$arch"
}
check_deb docker-ce "$DOCKER_CE_VERSION"
check_deb docker-ce-cli "$DOCKER_CE_CLI_VERSION"
check_deb containerd.io "$CONTAINERD_IO_VERSION"
check_deb docker-buildx-plugin "$DOCKER_BUILDX_PLUGIN_VERSION"
check_deb docker-compose-plugin "$DOCKER_COMPOSE_PLUGIN_VERSION"

sh /run/sbxr-bootstrap/apt.sh install -y --no-install-recommends \
    systemd systemd-sysv kmod nftables iptables ca-certificates e2fsprogs \
    udev dbus apparmor procps \
    qemu-user qemu-user-binfmt \
    /run/sbxr-debs/docker-ce.deb \
    /run/sbxr-debs/docker-ce-cli.deb \
    /run/sbxr-debs/containerd.io.deb \
    /run/sbxr-debs/docker-buildx-plugin.deb \
    /run/sbxr-debs/docker-compose-plugin.deb

# Foreign-architecture containers need static emulators registered with the F flag.
# F makes the kernel open the emulator at registration, so it works inside any container mount namespace.
for conf in /usr/lib/binfmt.d/qemu-*.conf; do
    grep -q ':[A-Z]*F[A-Z]*$' "$conf"
done
case "$arch" in
amd64) emulator=/usr/bin/qemu-aarch64 ;;
arm64) emulator=/usr/bin/qemu-x86_64 ;;
esac
test -e /usr/lib/binfmt.d/"$(basename "$emulator")".conf
ldd "$emulator" 2>&1 | grep -E -q 'not a dynamic executable|statically linked'

systemctl set-default multi-user.target
mkdir -p /sbxr/data

rm -f /usr/sbin/policy-rc.d /etc/apt/apt.conf.d/docker-*
rm -rf /var/lib/apt/lists/* /var/cache/apt/* /var/cache/debconf/*-old /var/lib/dpkg/*-old \
    /var/cache/ldconfig/aux-cache /var/log/apt /var/log/dpkg.log /var/log/alternatives.log \
    /tmp/* /var/tmp/*
rm -f /var/lib/dbus/machine-id
: >/etc/machine-id
EOF

# Drop generated Python bytecode only when a regular, non-symlink source file remains.
RUN <<'SH'
set -eu
find /usr/lib/python* -name '*.pyc' \( -type f -o -type l \) -exec sh -ec '
for cache do
    directory=${cache%/*}
    [ "${directory##*/}" = __pycache__ ] || continue
    name=${cache##*/}
    source=${directory%/*}/${name%%.*}.py
    [ -f "$source" ] && [ ! -L "$source" ] || continue
    rm -- "$cache"
done
' sh {} +
SH

RUN --mount=type=bind,from=guest-kernel,target=/run/sbxr-kernel <<EOF
set -eux
modules="/usr/lib/modules/$KERNEL_RELEASE"
mkdir -p "$modules" /boot /usr/share/doc/sbxr-kernel
install -m 0644 /run/sbxr-kernel/modules.builtin* "$modules/"
install -m 0644 /run/sbxr-kernel/System.map "/boot/System.map-$KERNEL_RELEASE"
install -m 0644 /run/sbxr-kernel/kernel.config "/boot/config-$KERNEL_RELEASE"
install -m 0644 /run/sbxr-kernel/kernel-NOTICE.txt /run/sbxr-kernel/COPYING /usr/share/doc/sbxr-kernel/
# There are no loadable modules to order. depmod still needs the empty input.
: >"$modules/modules.order"
depmod "$KERNEL_RELEASE"
modprobe --set-version "$KERNEL_RELEASE" --show-depends overlay | grep -q '^builtin overlay$'
EOF

RUN <<EOF
set -eux
# The root is read-only, so home directories live on the persistent /var overlay, as in Fedora CoreOS.
mv /root /var/roothome
ln -s var/roothome /root
mv /home /var/home
ln -s var/home /home
# Overrides systemd's home.conf, whose "Q /home" fails on the symlink.
cat >/etc/tmpfiles.d/home.conf <<'CONF'
d /var/home 0755 root root -
q /srv 0755 - - -
CONF

# mke2fs -d <tar> imports only the security.capability xattr, so it would drop this directory's POSIX ACLs.
# systemd-tmpfiles sets them again at boot on the /var overlay. sbxr-build rootfs-verify rejects other dropped xattrs.
journal=/var/log/journal
mode=$(stat -c %a "$journal")
owner=$(stat -c %u:%g "$journal")
rmdir "$journal"
mkdir "$journal"
chown "$owner" "$journal"
chmod "$mode" "$journal"
EOF

# tasks/image/build passes the directory in SBXR_GUEST_ROOT as the `guest` build context.
# Its tree is copied onto / (for example usr/libexec/sbxr/sbxr-guest and usr/lib/systemd/system/sbxr-guest.service).
# GUEST_UNITS names the units to enable. Both are empty until the guest agent exists.
ARG GUEST_UNITS=""
COPY --from=guest / /
RUN <<EOF
set -eux
for unit in $GUEST_UNITS; do
    systemctl enable "$unit"
done
EOF

FROM tools AS initramfs
ARG SOURCE_DATE_EPOCH
RUN --mount=type=bind,source=initramfs,target=/run/sbxr-src <<EOF
set -eux
mkdir -p /out
sbxr-build initramfs \
    --busybox /usr/bin/busybox \
    --init /run/sbxr-src/init \
    --epoch "$SOURCE_DATE_EPOCH" \
    --out /out/initramfs.cpio
EOF

FROM tools AS manifest
ARG KERNEL_RELEASE
RUN --mount=type=bind,from=rootfs,target=/run/sbxr-rootfs <<EOF
set -eux
mkdir -p /out
dpkg-query --admindir=/run/sbxr-rootfs/var/lib/dpkg -W -f '${Package}\t${Version}\t${Architecture}\n' |
    LC_ALL=C sort >/out/packages.tsv
cp "/run/sbxr-rootfs/usr/lib/modules/$KERNEL_RELEASE/modules.builtin" /out/kernel.modules.builtin
EOF

# Exported with the local exporter: kernel, initramfs, and the package list.
FROM scratch AS boot
COPY --from=guest-kernel /kernel /kernel
COPY --from=guest-kernel /kernel-NOTICE.txt /kernel-NOTICE.txt
COPY --from=initramfs /out/ /
COPY --from=manifest /out/ /

# Converts the exported rootfs tar (named context `rootfs-tar`) into the read-only root disk.
FROM tools AS root-ext4-build
ARG SOURCE_DATE_EPOCH
ARG ROOT_UUID
ARG ROOT_HASH_SEED
RUN --mount=type=bind,from=rootfs-tar,target=/run/sbxr-in <<EOF
set -eux
mkdir -p /out
tar_bytes=$(stat -c %s /run/sbxr-in/rootfs.tar)
# Headroom for ext4 metadata. Round to whole MiB so the size is a pure function of the tar size.
mib=$(( (tar_bytes + tar_bytes / 4) / 1048576 + 128 ))
truncate -s "${mib}M" /out/root.ext4
E2FSPROGS_FAKE_TIME="$SOURCE_DATE_EPOCH" mke2fs -q -F -t ext4 \
    -O ^has_journal -m 0 -b 4096 -L sbxr-root \
    -U "$ROOT_UUID" \
    -E "hash_seed=$ROOT_HASH_SEED,lazy_itable_init=0,nodiscard" \
    -d /run/sbxr-in/rootfs.tar /out/root.ext4
e2fsck -fn /out/root.ext4
sbxr-build rootfs-verify /run/sbxr-in/rootfs.tar /out/root.ext4
EOF

FROM scratch AS root-ext4
COPY --from=root-ext4-build /out/ /
