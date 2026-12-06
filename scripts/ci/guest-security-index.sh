#!/usr/bin/env bash
set -euo pipefail
# Each repository and architecture gets fresh lists, with no host sources or fallback cache.
arch=$1
origin=$2
work=$3
mkdir -p "$work/lists/partial" "$work/cache/archives/partial"
mirror=https://security.ubuntu.com/ubuntu
[[ $arch != arm64 ]] || mirror=https://ports.ubuntu.com/ubuntu-ports
suite=resolute-security
components='main restricted universe multiverse'
key=/usr/share/keyrings/ubuntu-archive-keyring.gpg
if [[ $origin == docker ]]; then
	mirror=https://download.docker.com/linux/ubuntu
	suite=resolute
	components=stable
	key=$PWD/images/docker.asc
fi
printf 'deb [arch=%s signed-by=%s] %s %s %s\n' "$arch" "$key" "$mirror" "$suite" "$components" >"$work/sources"
cat >"$work/apt.conf" <<EOF
#clear APT::Architectures;
APT::Architecture "$arch";
APT::Architectures { "$arch"; };
Dir::Etc::sourcelist "$work/sources";
Dir::Etc::sourceparts "-";
Dir::State::lists "$work/lists";
Dir::State::status "/dev/null";
Dir::Cache "$work/cache";
APT::Update::Error-Mode "any";
Acquire::AllowInsecureRepositories "false";
Acquire::AllowDowngradeToInsecureRepositories "false";
Acquire::Check-Valid-Until "true";
APT::Get::AllowUnauthenticated "false";
APT::Get::List-Cleanup "true";
EOF
apt-get -c "$work/apt.conf" update >&2
# apt expands this field, not Bash.
# shellcheck disable=SC2016
apt-get -c "$work/apt.conf" indextargets --format '$(FILENAME)' 'Created-By: Packages' >"$work/targets"
[[ -s $work/targets ]]
export PATH="$PATH:/usr/lib/apt"
while IFS= read -r file; do
	[[ -s $file ]]
	apt-helper cat-file "$file"
	printf '\n'
done <"$work/targets" >"$work/packages"
awk '
BEGIN { RS=""; FS="\n"; OFS="\t" }
{
	p=v=a=""
	for (i=1;i<=NF;i++) {
		if ($i ~ /^Package: /) p=substr($i,10)
		if ($i ~ /^Version: /) v=substr($i,10)
		if ($i ~ /^Architecture: /) a=substr($i,15)
	}
	if (p=="" || v=="" || a=="") exit 1
	print p,v,a
}' "$work/packages"
