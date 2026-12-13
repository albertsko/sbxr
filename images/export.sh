#!/usr/bin/env bash
set -euo pipefail

cd /
test -x /sbin/init
systemctl --root=/ is-enabled --quiet docker.service
systemctl --root=/ is-enabled --quiet containerd.service
test ! -s /etc/machine-id

exec tar --one-file-system --numeric-owner --xattrs --xattrs-include='security.capability' \
	--pax-option=delete=atime,delete=ctime --sort=name \
	--exclude=./{proc,sys,dev,run,lost+found} \
	--exclude=./etc/{hostname,resolv.conf,.pwd.lock} \
	--exclude='./tmp/*' --exclude='./var/tmp/*' --exclude='./var/log/*' \
	--exclude='./var/cache/apt/*' --exclude='./var/lib/apt/lists/*' \
	--exclude=./var/lib/{dpkg/lock,dpkg/lock-frontend,systemd/random-seed} \
	-cf - .
