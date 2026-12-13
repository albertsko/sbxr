#!/usr/bin/env bash
set -euo pipefail

if [[ ${GITHUB_ACTIONS:-} != true || ${RUNNER_ENVIRONMENT:-} != github-hosted ||
	${ImageOS:-} != ubuntu22 || $EUID == 0 || ! -d /run/systemd/system || ! -c /dev/kvm ]]; then
	echo 'Login tests require a disposable GitHub-hosted Ubuntu 22.04 KVM runner.' >&2
	exit 1
fi

binary=$(realpath "${SBXR_E2E_BINARY:?}")
image=$(realpath "${SBXR_E2E_DOCKER_IMAGE:?}")
[[ $binary == */bin/sbxr && -x $binary && -s $image ]]
package=${binary%/bin/sbxr}
user=sbxr-login-$BASHPID
home=/home/$user
linger=/var/lib/systemd/linger/$user
manager=
[[ ! -e $home && ! -L $home && ! -e $linger ]]

cleanup() {
	local result=$?
	set +e
	if [[ -n $manager ]]; then
		if ((result != 0)); then
			sudo -n journalctl -b --no-pager -n 80 "_UID=$uid"
		fi
		sudo -n timeout 60 systemctl stop "$manager" "user-runtime-dir@$uid.service"
		sudo -n pkill -KILL -u "$uid"
	fi
	if [[ -e $linger ]]; then
		sudo -n loginctl disable-linger "$user"
		result=1
	fi
	sudo -n userdel --remove "$user" || result=1
	exit "$result"
}

# Never reuse an account or grant the candidate access to the runner's home.
sudo -n groupadd --force kvm
sudo -n useradd --create-home --user-group --groups kvm --shell /usr/sbin/nologin "$user"
trap cleanup EXIT
trap 'exit 1' INT TERM
uid=$(id -u "$user")
[[ $uid =~ ^[1-9][0-9]+$ && $uid != "$EUID" ]]
manager="user@$uid.service"

# Avoid opening PAM sessions that could start the manager before the test.
as_user() {
	sudo -n setpriv --reuid="$uid" --regid="$user" --init-groups --no-new-privs \
		env -i HOME="$home" USER="$user" PATH=/usr/sbin:/usr/bin:/sbin:/bin XDG_RUNTIME_DIR="/run/user/$uid" \
		timeout -k 5 120 "$@"
}

sbxr() {
	as_user "$home/bin/sbxr" "$@"
}

login() {
	sudo -n timeout 60 systemctl start "$manager"
	local deadline=$((SECONDS + 90))
	until sbxr status dev --json | jq -e '.state == "running" and .workload == "running"' >/dev/null; do
		((SECONDS < deadline)) || return 1
		sleep 1
	done
	as_user systemctl --user is-active sbxr-login.service
}

logout_vm() {
	sudo -n timeout 60 systemctl stop "$manager"
	sbxr status dev --json | jq -e '.state == "stopped" and .autostart'
}

cd /
sudo -n chgrp kvm /dev/kvm
sudo -n chmod g+rw /dev/kvm
as_user test -r /dev/kvm
as_user test -w /dev/kvm
tar -C "$package" -cf - bin libexec | as_user tar -C "$home" -xf -
as_user tee "$home/image.tar" <"$image" >/dev/null
sbxr add dev --archive "$home/image.tar"
sbxr config dev --autostart --egress none
sbxr status dev --json | jq -e '.state == "stopped" and .autostart'
[[ ! -e $linger && $(systemctl show "$manager" -p ActiveState --value) == inactive ]]

# A guest shutdown hook distinguishes orderly logout from killing the VM.
login
sbxr exec dev -- sh -ec '
	timeout 45 sh -c "until test -S /run/systemd/private; do sleep .1; done"
	systemd-run --unit=logout-proof --remain-after-exit --service-type=oneshot \
		--property="ExecStop=/usr/bin/touch /logout-proof" /usr/bin/true
	test ! -e /logout-proof
'
logout_vm
login
sbxr exec dev -- test -f /logout-proof
logout_vm

sbxr config dev --autostart=false
as_user test ! -e "$home/.config/systemd/user/sbxr-login.service"
as_user test ! -L "$home/.config/systemd/user/default.target.wants/sbxr-login.service"
sbxr rm dev
