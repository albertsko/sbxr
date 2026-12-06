#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
root=$PWD
bash scripts/ci/release-artifact-ids-test.sh
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/candidate"
export FIXTURE="$tmp"
export GITHUB_RUN_ID=123 GITHUB_SHA=fixture GITHUB_REF_NAME=v1.2.3
export XDG_RUNTIME_DIR=/run/user/fixture DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/fixture/bus
cat >"$tmp/bin/sudo" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $* == 'sysctl -w net.ipv4.ip_unprivileged_port_start=443' ]] || {
	echo 'Verifier repeated shared runner setup.' >&2
	exit 1
}
touch "$FIXTURE/sysctl"
STUB
cat >"$tmp/bin/mise" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $XDG_RUNTIME_DIR == /run/user/fixture &&
	$DBUS_SESSION_BUS_ADDRESS == unix:path=/run/user/fixture/bus ]] || exit 1
[[ $* != 'run test:quickstart prepare' ]] || { touch "$FIXTURE/prepared"; exit 0; }
[[ -f $FIXTURE/prepared && -f $FIXTURE/sysctl && $3 == candidate/fixture_linux_amd64.tar.gz ]] || exit 1
touch "$FIXTURE/verified"
STUB
printf '#!/usr/bin/env bash\nset -euo pipefail\nexit 0\n' >"$tmp/bin/go"
cp "$tmp/bin/go" "$tmp/bin/sbxr-build"
cp "$tmp/bin/go" "$tmp/bin/sbxr-guest-artifact"
chmod +x "$tmp/bin/"*
touch "$tmp/candidate/fixture_linux_amd64.tar.gz"
printf '{"run":"123","commit":"fixture","tag":"v1.2.3","guest_digest":"fixture",
"archives":{"fixture_linux_amd64.tar.gz":"digest"}}\n' >"$tmp/candidate/record.json"
mkdir "$tmp/guest-layout"
export PATH="$tmp/bin:$PATH"
cd "$tmp"
result=0
"$BASH" "$root/scripts/ci/release-verify-linux.sh" >"$tmp/log" 2>&1 || result=$?
if [[ ! -e /dev/kvm && ($result == 0 || -f $tmp/verified) ]]; then
	echo 'FAIL: release verifier booted without KVM' >&2
	cat "$tmp/log" >&2
	exit 1
fi
if [[ -c /dev/kvm && -r /dev/kvm && -w /dev/kvm && ($result != 0 || ! -f $tmp/verified) ]]; then
	echo 'FAIL: prepared KVM verifier did not run quickstart' >&2
	cat "$tmp/log" >&2
	exit 1
fi
echo 'release-verify-linux-test: PASS'
