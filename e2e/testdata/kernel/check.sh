#!/usr/bin/env bash
# Run on Linux with the final .config, either offline or in the guest.
set -euo pipefail
config=$1
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
report=$work/report
gzip -dc "$(dirname "$0")/vendor/check-config.sh.upstream.gz" >"$work/check-config"
echo "07dd6666c6f1edb3c8f6e534aeb0926683967e4dca358c4e7df53582713f7f4d  $work/check-config" | sha256sum -c
NO_COLOR=1 sh "$work/check-config" "$config" >"$report" || true
cat "$report"
grep -Fx 'Generally Necessary:' "$report"
grep -Fx 'Optional Features:' "$report"
awk '
	/Generally Necessary:/{required=1}
	/Optional Features:/{required=0}
	required && /CONFIG_.*: missing/{print; bad=1}
	END{exit bad}
' "$report"
for flag in CGROUP_BPF USER_NS SECCOMP SECCOMP_FILTER BLK_DEV_THROTTLING CFS_BANDWIDTH \
	EXT4_FS EXT4_FS_POSIX_ACL EXT4_FS_SECURITY IKCONFIG_PROC BINFMT_SCRIPT SECURITY_APPARMOR OVERLAY_FS \
	NFT_CT NFT_FIB_IPV4 NFT_FIB_IPV6 NFT_FIB NFT_FWD_NETDEV NFT_MASQ NFT_NAT NFT_NUMGEN NFT_REDIR NFT_REJECT \
	NF_TABLES NF_TABLES_NETDEV; do
	grep -Fx "CONFIG_$flag=y" "$config" && continue
	echo "CONFIG_$flag must be builtin (=y)" >&2
	exit 1
done
grep -Fx '# CONFIG_MODULES is not set' "$config"
if grep -E '^CONFIG_.*=m$' "$config"; then
	echo 'Loadable kernel modules are not allowed' >&2
	exit 1
fi
if grep -q '^CONFIG_TSI=' "$config"; then
	exit 1
fi
