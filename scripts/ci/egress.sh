#!/usr/bin/env bash
set -euo pipefail

# Run only on a disposable Ubuntu KVM runner with an extracted candidate.
[[ $(uname -s) == Linux && $EUID != 0 && -x ${SBXR_E2E_BINARY:?} ]]
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

export GOPROXY=off GOTOOLCHAIN=local
go test -c -tags=egress -o "$work/egress.test" ./e2e
CGO_ENABLED=0 go build -o "$work/probe" ./scripts/ci/egress/testdata/main.go
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 \
	-subj /CN=api.sbxr.test -addext 'subjectAltName=DNS:api.sbxr.test,DNS:other.sbxr.test' \
	-keyout "$work/key.pem" -out "$work/server.pem"
printf 'nameserver 127.0.0.1\n' >"$work/resolv.conf"

# Only the namespace setup runs as root. No interfaces connect to the host.
# The PID namespace terminates orphaned owners even if the test times out.
sudo -n unshare --mount --propagation private --net --pid --fork --kill-child --mount-proc \
	/bin/bash -euc '
	ip link set lo up
	ip addr add 192.0.2.10/32 dev lo
	sysctl -q -w net.ipv4.ip_unprivileged_port_start=0
	mount --bind "$1/resolv.conf" /etc/resolv.conf
	mount --bind "$1/server.pem" /etc/ssl/certs/ca-certificates.crt
	# Force resolver discovery to use the private resolv.conf, not host D-Bus.
	if [[ -x /usr/bin/resolvectl ]]; then
		mount --bind /usr/bin/false /usr/bin/resolvectl
	fi
	exec setpriv --reuid="$SUDO_UID" --regid="$SUDO_GID" --init-groups --no-new-privs \
		env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME="$1" SBXR_E2E_BINARY="$2" \
		SBXR_EGRESS_DIR="$1" "$1/egress.test" -test.v -test.timeout=6m \
		-test.run="^TestGuestCredentialIsolation$"
' egress "$work" "$(realpath "$SBXR_E2E_BINARY")" | tee "$work/results"
grep -q '^--- PASS: TestGuestCredentialIsolation ' "$work/results"
