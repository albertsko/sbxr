#!/usr/bin/env bash
set -euxo pipefail

cd /tmp/kernel-acceptance
gzip -dc /proc/config.gz >running.config
config=running.config
for dir in /usr/lib/modules /boot; do
	[[ -d $dir ]] || continue
	unexpected=$(find "$dir" \( -name 'modules.*' -o -name '*.ko*' \
		-o -name 'System.map*' -o -name 'config-*' \) -print -quit)
	test -z "$unexpected"
done
bash check.sh "$config"
grep -Fx 'CONFIG_RANDOMIZE_BASE=y' "$config"
# Report boot diagnostics without publishing kernel addresses or changing pointer restrictions.
dmesg >boot-messages
kaslr=unconfirmed
if grep -Eiq 'KASLR (is )?disabled|Kernel Offset: disabled' boot-messages; then
	kaslr=disabled
elif grep -Eiq 'KASLR (is )?enabled' boot-messages; then
	kaslr=enabled
fi
rm boot-messages
printf 'KERNEL_KASLR_STATUS=%s\n' "$kaslr"
for controller in cpu cpuset io memory pids; do
	grep -w "$controller" /sys/fs/cgroup/cgroup.controllers
done
test "$(cat /sys/module/apparmor/parameters/enabled)" = Y
failed=$(systemctl --failed --no-legend --plain)
test -z "$failed"
test -c /dev/hvc0
test "$(cat /proc/sys/kernel/random/entropy_avail)" -gt 0
test "$(findmnt -no FSTYPE /etc)" = overlay
test "$(findmnt -no FSTYPE /sbxr/data)" = ext4

for dev in /sys/bus/virtio/drivers/virtio_balloon/virtio*; do
	features=$(cat "$dev/features")
	# Linux virtio sysfs prints negotiated bits starting at bit zero. REPORTING is bit 5.
	test "${features:5:1}" = 1
done
iptables --version | grep -F '(nf_tables)'
iptables -N SBXR_KERNEL_TEST
iptables -A SBXR_KERNEL_TEST -m addrtype --dst-type LOCAL -m conntrack --ctstate NEW -j RETURN
iptables -C SBXR_KERNEL_TEST -m addrtype --dst-type LOCAL -m conntrack --ctstate NEW -j RETURN
iptables -F SBXR_KERNEL_TEST
iptables -X SBXR_KERNEL_TEST

case "$(uname -m)" in
aarch64) emulator=x86_64 foreign=amd64 ;;
x86_64) emulator=aarch64 foreign=arm64 ;;
*) exit 1 ;;
esac
grep -Eq '^flags: [A-Z]*F[A-Z]*$' "/proc/sys/fs/binfmt_misc/qemu-$emulator"
test "$(readlink /usr/libexec/docker/docker-init)" = /usr/bin/tini-static
test -x /usr/bin/tini-static
if dpkg-query -W -f='${db:Status-Status}\n' tini 2>/dev/null | grep -qx installed; then
	echo 'unexpected dynamic tini package' >&2
	exit 1
fi
# shellcheck disable=SC2016 # dpkg-query expands the installed package field.
dpkg-query -W -f='${Built-Using}\n' tini-static | grep -E '(^|, )glibc \(= [^)]*\)'
docker run --rm --init kernel-alpine true
test "$(docker run --rm -v "$PWD/foreign:/foreign:ro" kernel-alpine /foreign)" = "$foreign"
docker run --rm -v "$PWD/seccomp:/seccomp:ro" kernel-alpine /seccomp check-filter
docker run --rm --memory 64m --pids-limit 32 kernel-alpine sh -ec '
	grep -Fx "docker-default (enforce)" /proc/self/attr/current
	grep -Eq "^Seccomp:[[:space:]]+2$" /proc/self/status
	test "$(cat /sys/fs/cgroup/memory.max)" = 67108864
	test "$(cat /sys/fs/cgroup/pids.max)" = 32'
# The Docker profile explicitly denies mount. Explicit AppArmor denies need not produce an audit record.
docker run --rm --cap-add SYS_ADMIN kernel-alpine sh -ec '
	grep -Fx "docker-default (enforce)" /proc/self/attr/current
	test $((0x$(awk "/CapEff:/{print \$2}" /proc/self/status) & (1 << 21))) -ne 0
	if error=$(LC_ALL=C mount -t tmpfs tmpfs /mnt 2>&1); then exit 1; fi
	echo "$error" | grep -F "Permission denied"'

test "$(findmnt -no FSTYPE /)" = ext4
findmnt -no OPTIONS / | tr ',' '\n' | grep -Fx ro
printf '#!/bin/sh\nprintf script-ok\n' >entry
chmod +x entry
output=$(docker run --rm -v "$PWD/entry:/entry:ro" --entrypoint /entry kernel-alpine)
test "$output" = script-ok

# Use only a Unix socket inside this privileged disposable container, never the outer Docker socket.
docker run -d --name kernel-dind --privileged --entrypoint dockerd kernel-dind-image --host=unix:///var/run/docker.sock
timeout 60 sh -c 'until docker exec kernel-dind docker info >/dev/null 2>&1; do sleep 1; done'
docker save kernel-busybox | docker exec -i kernel-dind docker load
printf 'FROM kernel-busybox\nRUN echo nested > /index.html\n' | docker exec -i kernel-dind docker build --pull=false -t kernel-inner -
docker exec kernel-dind docker network create kernel-net
docker exec kernel-dind docker run -d --name web --network kernel-net -p 127.0.0.1:18080:80 kernel-inner busybox httpd -f -p 80 -h /
docker exec kernel-dind docker logs web
docker exec kernel-dind docker run --rm --network kernel-net kernel-busybox wget -qO- http://web | grep -Fx nested
docker exec kernel-dind wget -qO- http://127.0.0.1:18080 | grep -Fx nested
docker rm -fv kernel-dind
printf 'KERNEL_ACCEPTANCE=%s\n' "$(uname -r)"
