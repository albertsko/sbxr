#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export SECURITY_FIXTURE=$work
mkdir "$work/bin"
export PATH="$work/bin:$PATH"
cat >"$work/releases.json" <<'JSON'
[[{"id":10,"tag_name":"v1.2.3","draft":false,"prerelease":false,"published_at":"2026-12-01",
"assets":[{"id":11,"name":"guest-checksums.txt"}]}]]
JSON
guest=$(printf 'a%.0s' {1..64})
source=$(printf 'b%.0s' {1..64})
printf 'sha256:%s  ghcr.io/albertsko/sbxr-guest:v1.2.3\n' "$guest" >"$work/checksums"
printf 'sha256:%s  ghcr.io/albertsko/sbxr-guest:v1.2.3-source\n' "$source" >>"$work/checksums"
for arch in amd64 arm64; do
	for file in kernel root.ext4; do
		printf '%s  linux-%s/%s\n' "$guest" "$arch" "$file" >>"$work/checksums"
	done
	printf 'binary\tversion\tarch\tsource\tsource_version\tbuilt_using\torigin\n' >"$work/$arch.tsv"
	{
		printf 'base\t1:2.0~rc1-1\t%s\tdifferent-source\t1\t\tubuntu\n' "$arch"
		printf 'common\t1\tall\tcommon\t1\t\tubuntu\n'
		printf 'docker-ce\t5:29-1\t%s\tmoby\t29\t\tdocker\n' "$arch"
	} >>"$work/$arch.tsv"
	printf 'Package: base\nVersion: 1:2.0~rc1-1\nArchitecture: %s\n\n' "$arch" >"$work/ubuntu-$arch"
	printf 'Package: common\nVersion: 1\nArchitecture: all\n\n' >>"$work/ubuntu-$arch"
	printf 'Package: docker-ce\nVersion: 5:29-1\nArchitecture: %s\n\n' "$arch" >"$work/docker-$arch"
done
cat >"$work/bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
*releases/assets/11*) cat "$SECURITY_FIXTURE/checksums" ;;
*releases*) cat "$SECURITY_FIXTURE/releases.json" ;;
*'issues?state=open'*) cat "$SECURITY_FIXTURE/issues.json" ;;
*--method*) printf '%s\n' "$*" >>"$SECURITY_FIXTURE/writes" ;;
*) exit 92 ;;
esac
SH
cat >"$work/bin/go" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
cat "$SECURITY_FIXTURE/${*: -1}.tsv"
SH
cat >"$work/bin/apt-get" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
config=$2
[[ ! -f "$SECURITY_FIXTURE/index-failure" ]] || exit 100
arch=$(sed -n 's/^APT::Architecture "\(.*\)";/\1/p' "$config")
source=$(sed -n 's/^Dir::Etc::sourcelist "\(.*\)";/\1/p' "$config")
repo=ubuntu
grep -q download.docker.com "$source" && repo=docker
if [[ $repo == ubuntu ]]; then
	grep -q 'resolute-security' "$source"
	! grep -q 'resolute-updates' "$source"
fi
grep -q 'signed-by=' "$source"
grep -q 'APT::Update::Error-Mode "any"' "$config"
[[ ${*: -1} != update ]] || exit 0
printf '%s\n' "$SECURITY_FIXTURE/$repo-$arch"
SH
cat >"$work/bin/apt-helper" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
cat "$2"
SH
# The Linux gate uses real dpkg. macOS fixtures cover the captured comparison answers.
if ! command -v dpkg >/dev/null; then
	cat >"$work/bin/dpkg" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == --compare-versions && $3 == gt ]] || exit 93
[[ $2 != "$4" ]] || exit 1
case "$2/$4" in
1:2.0-1/1:2.0~rc1-1 | 2/1 | 5:29-2/5:29-1) exit 0 ;;
0:99-1/1:2.0~rc1-1) exit 1 ;;
*) exit 94 ;;
esac
SH
fi
chmod +x "$work/bin/"*
[[ -f scripts/ci/guest-security.sh ]] || {
	echo 'missing security checker' >&2
	exit 1
}
bash scripts/ci/guest-security.sh >"$work/report"
[[ ! -s "$work/report" ]]
bash scripts/ci/guest-security-issue.sh "$work/report"
[[ ! -e $work/writes ]]
printf 'Package: base\nVersion: 1:2.0-1\nArchitecture: arm64\n\n' >>"$work/ubuntu-arm64"
printf 'Package: base\nVersion: 0:99-1\nArchitecture: amd64\n\n' >>"$work/ubuntu-amd64"
printf 'Package: common\nVersion: 2\nArchitecture: all\n\n' >>"$work/ubuntu-arm64"
printf 'Package: docker-ce\nVersion: 5:29-2\nArchitecture: arm64\n\n' >>"$work/docker-arm64"
bash scripts/ci/guest-security.sh >"$work/report"
grep -Fxq '| v1.2.3 | arm64 | base | 1:2.0~rc1-1 | 1:2.0-1 | ubuntu |' "$work/report"
grep -Fxq '| v1.2.3 | arm64 | common | 1 | 2 | ubuntu |' "$work/report"
grep -Fxq '| v1.2.3 | arm64 | docker-ce | 5:29-1 | 5:29-2 | docker |' "$work/report"
[[ $(grep -c '^| v' "$work/report") == 3 ]]
printf '[[]]\n' >"$work/issues.json"
bash scripts/ci/guest-security-issue.sh "$work/report"
[[ $(wc -l <"$work/writes") -eq 1 ]]
jq -n --rawfile body "$work/report" '[[{number:42,body:$body}]]' >"$work/issues.json"
bash scripts/ci/guest-security-issue.sh "$work/report"
[[ $(wc -l <"$work/writes") -eq 1 ]]
printf '\nAdditional finding\n' >>"$work/report"
bash scripts/ci/guest-security-issue.sh "$work/report"
[[ $(wc -l <"$work/writes") -eq 2 ]]
grep -q -- '--method PATCH repos/albertsko/sbxr/issues/42' "$work/writes"
touch "$work/index-failure"
if bash scripts/ci/guest-security.sh >"$work/report"; then
	echo 'accepted unavailable or unsigned index' >&2
	exit 1
fi
[[ ! -s "$work/report" ]]
rm "$work/index-failure"
cp "$work/docker-arm64" "$work/docker-saved"
printf 'Package: unrelated\nVersion: 1\nArchitecture: arm64\n\n' >"$work/docker-arm64"
if bash scripts/ci/guest-security.sh >"$work/report"; then
	echo 'accepted missing installed vendor binary' >&2
	exit 1
fi
[[ ! -s $work/report ]]
mv "$work/docker-saved" "$work/docker-arm64"
cp "$work/releases.json" "$work/stable"
jq '.[0][0].assets=[]' "$work/stable" >"$work/releases.json"
if bash scripts/ci/guest-security.sh; then
	echo 'accepted missing post-cutover checksums' >&2
	exit 1
fi
jq '.[0][0].assets=[] | .[0][0].tag_name="v0.1.3"' "$work/stable" >"$work/releases.json"
bash scripts/ci/guest-security.sh >"$work/report"
[[ ! -s $work/report ]]
cp "$work/stable" "$work/releases.json"
sed 's/v1.2.3/vfuture/g' "$work/releases.json" >"$work/new"
mv "$work/new" "$work/releases.json"
if bash scripts/ci/guest-security.sh; then
	echo 'accepted unknown release format' >&2
	exit 1
fi
echo 'guest security fixtures passed'
