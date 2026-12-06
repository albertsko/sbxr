#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
temporary=$(mktemp -d)
trap 'rm -rf "$temporary"' EXIT
cat >"$temporary/rows" <<'EOF'
Package: z-bin
Version: 2:3.0-1+b1
Architecture: arm64
Source: source-name
Source-Version: 2:3.0-1
Built-Using: first (= 1:2.0-1),
 second (= 3.0-2)
Status: install ok installed

Package: a-data
Version: 1.0-1
Architecture: all
Source: a-data
Source-Version: 1.0-1
Built-Using:
Status: hold ok installed

Package: removed
Version: 9
Architecture: arm64
Source: removed
Source-Version: 9
Built-Using:
Status: deinstall ok config-files

EOF
printf '%s\n' \
	$'binary\tversion\tarch\tsource\tsource_version\tbuilt_using\torigin' \
	$'a-data\t1.0-1\tall\ta-data\t1.0-1\t\tubuntu' \
	$'z-bin\t2:3.0-1+b1\tarm64\tsource-name\t2:3.0-1\tfirst (= 1:2.0-1), second (= 3.0-2)\tubuntu' \
	>"$temporary/want"
bash images/package-manifest.sh - <"$temporary/rows" >"$temporary/got"
diff -u "$temporary/want" "$temporary/got"
printf 'PASS exact package manifest\n'
cat >"$temporary/docker-row" <<'EOF'
Package: docker-ce
Version: 5:29.10.1-1~ubuntu.26.04~resolute
Architecture: arm64
Source: docker-ce
Source-Version: 5:29.10.1-1~ubuntu.26.04~resolute
Built-Using:
Status: install ok installed

EOF
bash images/package-manifest.sh - <"$temporary/docker-row" >"$temporary/got"
printf '%s\n' \
	$'binary\tversion\tarch\tsource\tsource_version\tbuilt_using\torigin' \
	$'docker-ce\t5:29.10.1-1~ubuntu.26.04~resolute\tarm64\tdocker-ce\t5:29.10.1-1~ubuntu.26.04~resolute\t\tdocker' \
	>"$temporary/docker-want"
diff -u "$temporary/docker-want" "$temporary/got"
sed 's/5:29/29/g' "$temporary/docker-row" >"$temporary/bad-row"
if bash images/package-manifest.sh - <"$temporary/bad-row" >"$temporary/got" 2>"$temporary/error"; then
	echo 'FAIL accepted Docker version without epoch' >&2
	exit 1
fi
grep -q 'unapproved Docker version' "$temporary/error"
sed '/^Source-Version:/d' "$temporary/rows" >"$temporary/bad-row"
if bash images/package-manifest.sh - <"$temporary/bad-row" >"$temporary/got" 2>"$temporary/error"; then
	echo 'FAIL accepted incomplete package identity' >&2
	exit 1
fi
grep -q 'incomplete installed package identity' "$temporary/error"

if [[ "${1:-}" == --linux ]]; then
	mkdir -p "$temporary/dpkg"
	cat >"$temporary/dpkg/status" <<'EOF'
Package: z-bin
Status: install ok installed
Architecture: arm64
Version: 2:3.0-1+b1
Source: source-name (2:3.0-1)
Built-Using: first (= 1:2.0-1),
 second (= 3.0-2)
Maintainer: Test <test@example.com>
Description: fixture

Package: a-data
Status: hold ok installed
Architecture: all
Version: 1.0-1
Maintainer: Test <test@example.com>
Description: fixture

Package: removed
Status: deinstall ok config-files
Architecture: arm64
Version: 9
Maintainer: Test <test@example.com>
Description: fixture

EOF
	# shellcheck disable=SC1091
	source images/packages.env
	cp images/{package-manifest.sh,packages.env} "$temporary/"
	tar --no-xattrs -C "$temporary" -cf - dpkg package-manifest.sh packages.env |
		docker run --rm -i "$UBUNTU_IMAGE" bash -euo pipefail -c \
			'mkdir /fixture; cd /fixture; tar -xf -; bash package-manifest.sh /fixture/dpkg' >"$temporary/got"
	diff -u "$temporary/want" "$temporary/got"
	printf 'PASS real Linux dpkg query\n'
fi
mkdir -p "$temporary/bin" "$temporary/guest"
cat >"$temporary/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
touch "$DOCKER_CALLED"
exit 1
SH
chmod +x "$temporary/bin/docker"
result=0
output=$(PATH="$temporary/bin:$PATH" DOCKER_CALLED="$temporary/docker-called" \
	BUILDX_BUILDER=provided SBXR_GUEST_ROOT="$temporary/guest" \
	bash tasks/image/build --arch arm64 --no-cache 2>&1) || result=$?
if [[ $result != 1 || $output != *'--no-cache cannot be combined with BUILDX_BUILDER'* ||
	-f "$temporary/docker-called" ]]; then
	printf 'FAIL cold supplied builder: status=%s\n%s\n' "$result" "$output" >&2
	exit 1
fi
printf 'PASS cold supplied builder rejected before Docker\n'

reject_release() {
	local expected=$1
	shift
	local output
	if output=$(PATH="$temporary/bin:$PATH" DOCKER_CALLED="$temporary/docker-called" \
		bash tasks/image/build "$@" 2>&1); then
		echo "FAIL accepted release: $*" >&2
		exit 1
	fi
	[[ "$output" == *"$expected"* && ! -e "$temporary/docker-called" ]] || {
		printf 'FAIL expected %s, got %s\n' "$expected" "$output" >&2
		exit 1
	}
}
reject_release 'release requires --kernel-dir' --arch arm64 --release --out "$temporary/new"
reject_release 'output already exists' --arch arm64 --release --kernel-dir "$temporary/guest" --out "$temporary/guest"
SBXR_GUEST_ROOT="" reject_release 'release rejects guest overlays' \
	--arch arm64 --release --kernel-dir "$temporary/guest" --out "$temporary/new"
SBXR_GUEST_UNITS="" reject_release 'release rejects guest overlays' \
	--arch arm64 --release --kernel-dir "$temporary/guest" --out "$temporary/new"
case "$(uname -m)" in
arm64 | aarch64) opposite=amd64 ;;
*) opposite=arm64 ;;
esac
reject_release 'native architecture only' --arch "$opposite" --release \
	--kernel-dir "$temporary/guest" --out "$temporary/new"
printf 'PASS release guards\n'

native=arm64
[[ "$opposite" != arm64 ]] || native=amd64
printed=$(PATH="$temporary/bin:$PATH" DOCKER_CALLED="$temporary/docker-called" \
	XDG_CACHE_HOME="$temporary/cache" bash tasks/image/build --arch "$native" --print-dir)
[[ "$printed" == "$temporary/cache/sbxr/deps/image/dev/linux-$native" &&
	! -e "$temporary/cache" && ! -e "$temporary/docker-called" ]]
printf 'PASS print-dir has no build or filesystem side effects\n'
