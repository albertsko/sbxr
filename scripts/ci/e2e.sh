#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

if [[ "${1:-}" == coverage ]]; then
	work="$(mktemp -d)"
	trap 'rm -rf -- "$work"' EXIT
	go -C e2e list ./... >"$work/all"
	for group in suite helpers; do
		SBXR_E2E_GROUP="$group" tasks/test-e2e --list-packages >>"$work/shards"
	done
	diff <(sort "$work/all") <(sort "$work/shards")
	go -C e2e test ./internal/suite
	exit 0
fi

case "${SBXR_E2E_SHARD:-}" in
core | egress | lifecycle | recovery | helpers) ;;
*)
	printf 'unknown e2e shard: %s\n' "${SBXR_E2E_SHARD:-}" >&2
	exit 1
	;;
esac

sudo sysctl -w net.ipv4.ip_unprivileged_port_start=0
mise run deps
mise run build
mise run test:e2e:images
root="$(sudo mktemp /etc/ssl/certs/sbxr-e2e-XXXXXXXX.pem)"
trap 'sudo rm -f -- "$root"' EXIT
sudo chown "$(id -u):$(id -g)" "$root"
SBXR_E2E_HOST_ROOT_FILE="$root" mise run test:e2e
