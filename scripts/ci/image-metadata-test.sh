#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
arch=${1:?usage: image-metadata-test.sh ARCH}
case "$(uname -m)/$arch" in
aarch64/arm64 | arm64/arm64 | x86_64/amd64) ;;
*)
	echo 'native architecture only' >&2
	exit 1
	;;
esac
# shellcheck disable=SC1091
source images/packages.env
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/guest"
args=()
for pin in UBUNTU_IMAGE DOCKER_CE_VERSION DOCKER_CE_CLI_VERSION CONTAINERD_IO_VERSION DOCKER_BUILDX_PLUGIN_VERSION; do
	args+=(--build-arg "$pin=${!pin}")
done
docker buildx build --platform "linux/$arch" --file images/Dockerfile --target root-ext4 \
	--build-context "guest=$work/guest" --build-arg METADATA_TEST=1 \
	"${args[@]}" --output "type=local,dest=$work/out" images
docker run --rm --privileged -i -e DEBIAN_FRONTEND=noninteractive \
	-v "$work/out:/images:ro" "$UBUNTU_IMAGE" bash -euo pipefail <<'SH'
apt-get -o APT::Update::Error-Mode=any update >/dev/null
apt-get install -y --no-install-recommends acl libcap2-bin e2fsprogs >/dev/null
mkdir /rootfs
mount -o loop,ro,noload /images/root.ext4 /rootfs
trap 'umount /rootfs' EXIT
test "$(getcap /rootfs/metadata-test/cap)" = '/rootfs/metadata-test/cap cap_net_bind_service=ep'
getfacl -cn /rootfs/metadata-test/cap >/actual
printf 'user::rw-\nuser:12345:r--\ngroup::r--\nmask::r--\nother::r--\n\n' >/expected
diff -u /expected /actual
getfacl -cn /rootfs/metadata-test/dir >/actual
printf 'user::rwx\ngroup::r-x\nother::r-x\ndefault:user::rwx\ndefault:user:12345:r-x\ndefault:group::r-x\ndefault:mask::r-x\ndefault:other::r-x\n\n' >/expected
diff -u /expected /actual
! tune2fs -l /images/root.ext4 | grep '^Filesystem features:.*has_journal'
test "$(blkid -s LABEL -o value /images/root.ext4)" = sbxr-root
findmnt -no OPTIONS /rootfs | grep -Eq '(^|,)ro(,|$)'
! touch /rootfs/must-not-write
echo 'PASS mounted ext4 capabilities, ACLs, label, journal and read-only state'
SH
