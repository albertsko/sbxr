#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
temporary=$(mktemp -d)
trap 'rm -rf "$temporary"' EXIT
# Execute the production preference heredoc, with the same package values as the image build.
awk '
/^cat >\/etc\/apt\/preferences.d\/sbxr-docker <<PREFERENCES$/ { print "cat <<PREFERENCES"; copying = 1; next }
copying { print }
copying && /^PREFERENCES$/ { exit }
' images/Dockerfile >"$temporary/preferences.sh"
if [[ ! -s "$temporary/preferences.sh" ]]; then
	echo 'FAIL missing approved Docker apt preferences' >&2
	exit 1
fi
bash -c 'source images/packages.env; source "$1"' bash "$temporary/preferences.sh" >"$temporary/preferences"
# shellcheck disable=SC1091
source images/packages.env
mkdir -p "$temporary/repo"
for selection in \
	"docker-ce=$DOCKER_CE_VERSION" "docker-ce-cli=$DOCKER_CE_CLI_VERSION" \
	"containerd.io=$CONTAINERD_IO_VERSION" "docker-buildx-plugin=$DOCKER_BUILDX_PLUGIN_VERSION" \
	"ubuntu-fixture=1"; do
	package=${selection%%=*}
	version=${selection#*=}
	printf 'Package: %s\nStatus: install ok installed\nVersion: %s\nArchitecture: all\nDescription: fixture\n\n' \
		"$package" "$version" >>"$temporary/status"
	for available in "$version" "$version+newer"; do
		printf 'Package: %s\nVersion: %s\nArchitecture: all\nFilename: ./%s.deb\nSize: 1\nDescription: fixture\n\n' \
			"$package" "$available" "$package" >>"$temporary/repo/Packages"
	done
done
cat >"$temporary/check.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
cd /fixture
mkdir -p lists/partial cache/archives/partial preferences.d
echo 'deb [trusted=yes] file:/fixture/repo ./' >sources.list
options=(
	-o Dir::Etc::sourcelist=/fixture/sources.list -o Dir::Etc::sourceparts=-
	-o Dir::Etc::preferences=/fixture/preferences -o Dir::Etc::preferencesparts=/fixture/preferences.d
	-o Dir::State::status=/fixture/status -o Dir::State::lists=/fixture/lists
	-o Dir::Cache=/fixture/cache -o APT::Get::List-Cleanup=0
)
# This test-only local index has no network sources and does not install any packages.
apt-get "${options[@]}" -o APT::Update::Error-Mode=any update >/dev/null
apt-get "${options[@]}" -s dist-upgrade >pending
if grep -q '^0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.$' pending; then
	echo 'FAIL accepted pending Ubuntu upgrade' >&2
	exit 1
fi
grep -q '^Inst ubuntu-fixture ' pending
if grep -Eq '^Inst (docker-ce|docker-ce-cli|containerd.io|docker-buildx-plugin) ' pending; then
	echo 'FAIL selected newer unapproved Docker version' >&2
	cat pending >&2
	exit 1
fi
sed -i '/^Package: ubuntu-fixture$/,/^$/s/^Version: 1$/Version: 1+newer/' status
apt-get "${options[@]}" -s dist-upgrade >current
grep -q '^0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.$' current
printf 'PASS approved Docker versions remain selected; pending Ubuntu upgrade fails\n'
SH
tar --no-xattrs -C "$temporary" -cf - preferences status repo check.sh |
	docker run --rm -i "$UBUNTU_IMAGE" bash -euo pipefail -c \
		'mkdir /fixture; cd /fixture; tar -xf -; bash check.sh'
