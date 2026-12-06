# check=skip=InvalidDefaultArgInFrom
# Built by tasks/image/build, with guest pins from packages.env.
# The task also sets BUILDKIT_SYNTAX to the pinned Dockerfile frontend.

ARG UBUNTU_IMAGE

FROM ${UBUNTU_IMAGE} AS base
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
ENV DEBIAN_FRONTEND=noninteractive \
    LC_ALL=C.UTF-8 \
    PERL_HASH_SEED=0 \
    PERL_PERTURB_KEYS=0
# Build-only tools. Nothing from this stage reaches the root image.
FROM base AS tools
RUN <<EOF
set -eux
apt-get -o APT::Update::Error-Mode=any update
apt-get install -y --no-install-recommends e2fsprogs acl libcap2-bin perl ca-certificates
: >/empty
EOF

FROM base AS installed
ARG DOCKER_CE_VERSION
ARG DOCKER_CE_CLI_VERSION
ARG CONTAINERD_IO_VERSION
ARG DOCKER_BUILDX_PLUGIN_VERSION
COPY --chmod=0644 docker.asc /etc/apt/keyrings/docker.asc
COPY --chmod=0644 vendor-notices/ /usr/share/doc/sbxr-vendor/
COPY --chmod=0644 vendor-sources.tsv /usr/share/doc/sbxr-vendor/vendor-sources.tsv
RUN <<EOF
set -eux
arch=$(dpkg --print-architecture)
# Keep the base image's architecture-specific Ubuntu mirrors and signature scope.
sed -i 's/^Types: deb$/Types: deb deb-src/' /etc/apt/sources.list.d/ubuntu.sources
cat >/etc/apt/apt.conf.d/99sbxr-auth <<'CONF'
APT::Update::Error-Mode "any";
Acquire::AllowInsecureRepositories "false";
Acquire::AllowDowngradeToInsecureRepositories "false";
Acquire::Check-Valid-Until "true";
APT::Get::AllowUnauthenticated "false";
APT::Get::Always-Include-Phased-Updates "true";
CONF
apt-get -o APT::Update::Error-Mode=any update
apt-get install -y --no-install-recommends ca-certificates
cat >/etc/apt/sources.list.d/docker.sources <<SOURCE
Types: deb
URIs: https://download.docker.com/linux/ubuntu
Suites: resolute
Components: stable
Architectures: $arch
Signed-By: /etc/apt/keyrings/docker.asc
SOURCE
cat >/etc/apt/preferences.d/sbxr-docker <<PREFERENCES
Package: docker-ce
Pin: version $DOCKER_CE_VERSION
Pin-Priority: 1001

Package: docker-ce-cli
Pin: version $DOCKER_CE_CLI_VERSION
Pin-Priority: 1001

Package: containerd.io
Pin: version $CONTAINERD_IO_VERSION
Pin-Priority: 1001

Package: docker-buildx-plugin
Pin: version $DOCKER_BUILDX_PLUGIN_VERSION
Pin-Priority: 1001
PREFERENCES
apt-get -o APT::Update::Error-Mode=any update
apt-get dist-upgrade -y --no-remove
apt-get install -y --no-install-recommends \
    systemd systemd-sysv iptables ca-certificates e2fsprogs tini tini-static \
    udev dbus apparmor procps \
    qemu-user qemu-user-binfmt \
    "docker-ce=$DOCKER_CE_VERSION" \
    "docker-ce-cli=$DOCKER_CE_CLI_VERSION" \
    "containerd.io=$CONTAINERD_IO_VERSION" \
    "docker-buildx-plugin=$DOCKER_BUILDX_PLUGIN_VERSION"
# Use Ubuntu's static init, whose Built-Using records its libc source identity.
test -x /usr/bin/tini-static
rm /usr/libexec/docker/docker-init
ln -s /usr/bin/tini-static /usr/libexec/docker/docker-init
# Refuse held packages or any remaining upgrades, including phased security updates.
test -z "$(apt-mark showhold)"
apt-get -s dist-upgrade > /run/remaining-upgrades
grep -q '^0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.$' /run/remaining-upgrades
rm /run/remaining-upgrades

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
# Only the opposite architecture is part of the guest workload contract.
find /usr/bin -maxdepth 1 -name 'qemu-*' ! -path "$emulator" -delete
find /usr/lib/binfmt.d -maxdepth 1 -name 'qemu-*.conf' ! -name "$(basename "$emulator").conf" -delete

systemctl set-default multi-user.target
mkdir -p /sbxr/data /dev /proc /sys /run /var/lib/docker /var/lib/containerd

rm -f /usr/sbin/policy-rc.d /etc/apt/apt.conf.d/docker-*
rm -rf /var/cache/apt/* /var/cache/debconf/*-old /var/lib/dpkg/*-old \
    /var/cache/ldconfig/aux-cache /var/log/apt /var/log/dpkg.log /var/log/alternatives.log \
    /tmp/* /var/tmp/*
rm -f /var/lib/dbus/machine-id
: >/etc/machine-id
EOF
# Collect against the installed solve's signed indexes, never a second apt update.
FROM tools AS source-collection
ARG COLLECT_SOURCES=0
RUN --mount=type=bind,from=installed,source=/var/lib/apt/lists,target=/var/lib/apt/lists \
    --mount=type=bind,from=installed,source=/etc/apt,target=/etc/apt \
    --mount=type=bind,from=installed,source=/usr/share/doc,target=/usr/share/doc \
    --mount=type=bind,from=installed,source=/var/lib/dpkg,target=/run/guest-dpkg \
    --mount=type=bind,source=.,target=/run/sbxr-image <<EOF
set -eux
mkdir /out
bash /run/sbxr-image/package-manifest.sh /run/guest-dpkg >/out/packages.tsv
if [ "$COLLECT_SOURCES" = 1 ]; then
    bash /run/sbxr-image/collect-sources.sh /out/packages.tsv /run/sbxr-image/vendor-sources.tsv /out/sources
fi
EOF
FROM installed AS rootfs
RUN rm -rf /var/lib/apt/lists/*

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

EOF

# The guest context contains only test instrumentation and the transitional amd64 shutdown hook.
# Production agents and units come from the host archive, installed into /run by PID 1.
ARG GUEST_UNITS=""
COPY --from=guest / /
RUN <<EOF
set -eux
for unit in $GUEST_UNITS; do
    systemctl enable "$unit"
done
EOF

# COPY avoids BuildKit's special /etc mounts hiding the empty bind targets.
COPY --from=tools /empty /etc/hostname
COPY --from=tools /empty /etc/resolv.conf

# Test-only metadata is created in Linux before the same directory import used by releases.
ARG METADATA_TEST=0
RUN --mount=type=bind,from=tools,target=/run/tools <<EOF
if [ "$METADATA_TEST" = 1 ]; then
    export LD_LIBRARY_PATH="/run/tools/usr/lib/$(uname -m)-linux-gnu"
    mkdir -m 755 -p /metadata-test/dir
    touch /metadata-test/cap
    chmod 644 /metadata-test/cap
    /run/tools/usr/sbin/setcap cap_net_bind_service=ep /metadata-test/cap
    /run/tools/usr/bin/setfacl -m u:12345:r /metadata-test/cap
    /run/tools/usr/bin/setfacl -m d:u:12345:rx /metadata-test/dir
fi
EOF


# Import the final Linux directory directly. No archiver or root-tree COPY may drop its ACLs.
FROM tools AS root-ext4-build
RUN --mount=type=bind,from=rootfs,target=/run/sbxr-root <<EOF
set -eux
mkdir -p /out
root=/run/sbxr-root
blocks=$(du -sk "$root" | cut -f1)
entries=$(find "$root" -printf '.\n' | wc -l)
# Reserve data headroom and explicit inodes for many small package files.
mib=$((blocks * 5 / 4 / 1024 + entries * 512 / 1048576 + 128))
inodes=$((entries + entries / 4 + 1024))
mke2fs -q -F -t ext4 -O ^has_journal -m 0 -b 4096 -N "$inodes" -L sbxr-root \
    -d "$root" /out/root.ext4 "${mib}M"
e2fsck -fn /out/root.ext4
EOF

FROM scratch AS root-ext4
COPY --from=root-ext4-build /out/ /

FROM root-ext4 AS image
COPY --from=guest-kernel /kernel /kernel
COPY --from=guest-boot /initramfs.cpio /initramfs.cpio
COPY --from=source-collection /out/ /
