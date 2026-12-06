#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
temporary=$(mktemp -d)
trap 'rm -rf "$temporary"' EXIT
# shellcheck disable=SC1091
source images/packages.env
mkdir -p "$temporary/images"
cp images/packages.env "$temporary/images/"
if [[ -f images/check-ubuntu-upgrades.sh ]]; then
	cp images/check-ubuntu-upgrades.sh "$temporary/images/"
fi
cat >"$temporary/check.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
cd /fixture
# shellcheck disable=SC1091
source images/packages.env
mkdir -p ubuntu docker lists/partial cache/archives/partial preferences.d sources.list.d
for selection in \
	"docker-ce=$DOCKER_CE_VERSION" "docker-ce-cli=$DOCKER_CE_CLI_VERSION" \
	"containerd.io=$CONTAINERD_IO_VERSION" "docker-buildx-plugin=$DOCKER_BUILDX_PLUGIN_VERSION" \
	"ubuntu-fixture=1"; do
	package=${selection%%=*}
	version=${selection#*=}
	printf 'Package: %s\nStatus: install ok installed\nVersion: %s\nArchitecture: all\nDescription: fixture\n\n' \
		"$package" "$version" >>status
	repo=docker
	[[ "$package" != ubuntu-fixture ]] || repo=ubuntu
	for available in "$version" "$version+newer"; do
		printf 'Package: %s\nVersion: %s\nArchitecture: all\nFilename: ./%s.deb\nSize: 1\nDescription: fixture\n\n' \
			"$package" "$available" "$package" >>"$repo/Packages"
	done
done
gzip -k ubuntu/Packages docker/Packages
touch sources.list
cat >sources.list.d/docker.sources <<'SOURCE'
Types: deb
URIs: file:/fixture/docker
Suites: ./
Trusted: yes
SOURCE
cat >ubuntu.sources <<'SOURCE'
Types: deb
URIs: file:/fixture/ubuntu
Suites: ./
Trusted: yes
SOURCE
options=(
	-o Dir::Etc::sourcelist=/fixture/sources.list -o Dir::Etc::sourceparts=/fixture/sources.list.d
	-o Dir::Etc::preferences=/fixture/preferences -o Dir::Etc::preferencesparts=/fixture/preferences.d
	-o Dir::State::status=/fixture/status -o Dir::State::lists=/fixture/lists
	-o Dir::Cache=/fixture/cache -o APT::Get::List-Cleanup=0
)
# This test-only local index has no network sources and does not install any packages.
apt-get "${options[@]}" -o APT::Update::Error-Mode=any update >/dev/null
export UBUNTU_SOURCES=/fixture/ubuntu.sources
apt-get "${options[@]}" -o Dir::Etc::sourcelist="$UBUNTU_SOURCES" \
	-o APT::Update::Error-Mode=any update >/dev/null
result=0
bash images/check-ubuntu-upgrades.sh "${options[@]}" >output 2>pending || result=$?
if [[ "$result" != 1 ]] || ! grep -q '^Inst ubuntu-fixture ' pending; then
	echo 'FAIL expected pending Ubuntu upgrade to exit 1 and name ubuntu-fixture' >&2
	cat pending >&2
	exit 1
fi
test ! -s output
sed -i '/^Package: ubuntu-fixture$/,/^$/s/^Version: 1$/Version: 1+newer/' status
if ! bash images/check-ubuntu-upgrades.sh "${options[@]}" >output 2>current; then
	echo 'FAIL newer Docker releases must not count as pending Ubuntu upgrades' >&2
	cat current >&2
	exit 1
fi
test ! -s output
test ! -s current
printf 'PASS newer Docker releases are ignored; pending Ubuntu upgrade fails\n'
sed -i '/^Version: 1+newer$/a Depends: ubuntu-dep' ubuntu/Packages
printf 'Package: ubuntu-dep\nVersion: 1\nArchitecture: all\nFilename: ./dep.deb\nSize: 1\nDescription: fixture\n\n' \
	>>ubuntu/Packages
gzip -kf ubuntu/Packages
rm -rf lists
mkdir -p lists/partial
apt-get "${options[@]}" -o Dir::Etc::sourcelist="$UBUNTU_SOURCES" \
	-o APT::Update::Error-Mode=any update >/dev/null
sed -i '/^Package: ubuntu-fixture$/,/^$/s/^Version: 1+newer$/Version: 1/' status
result=0
bash images/check-ubuntu-upgrades.sh "${options[@]}" >output 2>pending || result=$?
test "$result" = 1
grep -q '^Inst ubuntu-fixture ' pending
grep -q '^Inst ubuntu-dep ' pending
test ! -s output
printf 'PASS pending Ubuntu upgrade requiring a new dependency fails\n'
sed -i '/^Package: ubuntu-dep$/a Conflicts: docker-ce' ubuntu/Packages
gzip -kf ubuntu/Packages
rm -rf lists
mkdir -p lists/partial
apt-get "${options[@]}" -o Dir::Etc::sourcelist="$UBUNTU_SOURCES" \
	-o APT::Update::Error-Mode=any update >/dev/null
result=0
bash images/check-ubuntu-upgrades.sh "${options[@]}" >output 2>pending || result=$?
test "$result" = 1
grep -q '^The following packages have been kept back:$' pending
grep -q '^  ubuntu-fixture' pending
test ! -s output
printf 'PASS kept-back Ubuntu upgrade fails\n'
SH
tar --no-xattrs -C "$temporary" -cf - images check.sh |
	docker run --rm -i "$UBUNTU_IMAGE" bash -euo pipefail -c \
		'mkdir /fixture; cd /fixture; tar -xf -; bash check.sh'
