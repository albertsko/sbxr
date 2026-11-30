#!/usr/bin/env bash
# Run on Linux with the final .config, either offline or in the guest.
set -euo pipefail
config=$1
report=$(mktemp)
trap 'rm -f "$report"' EXIT
NO_COLOR=1 sh "$(dirname "$0")/vendor/check-config.sh.upstream" "$config" >"$report" || true
cat "$report"
grep -Fx 'Generally Necessary:' "$report"
grep -Fx 'Optional Features:' "$report"
awk '/Generally Necessary:/{required=1} /Optional Features:/{required=0} required && /CONFIG_.*: missing/{print; bad=1} END{exit bad}' "$report"
for flag in CGROUP_BPF USER_NS SECCOMP SECCOMP_FILTER BLK_DEV_THROTTLING CFS_BANDWIDTH EXT4_FS_POSIX_ACL EXT4_FS_SECURITY SECURITY_APPARMOR OVERLAY_FS NFT_CT NFT_FIB_IPV4 NFT_FIB_IPV6 NFT_FIB NFT_FWD_NETDEV NFT_MASQ NFT_NAT NFT_NUMGEN NFT_REDIR NFT_REJECT NF_TABLES NF_TABLES_NETDEV; do
	grep -E "CONFIG_$flag: enabled( \\(as module\\))?$" "$report"
done
if grep -q '^CONFIG_TSI=' "$config"; then
	exit 1
fi
