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
	-v "$PWD/scripts/ci/image-filesystem-check.sh:/check-filesystem:ro" \
	-v "$work/out:/images:ro" "$UBUNTU_IMAGE" bash -euo pipefail <<'SH'
apt-get -o APT::Update::Error-Mode=any update >/dev/null
apt-get install -y --no-install-recommends acl libcap2-bin e2fsprogs >/dev/null
mkdir /rootfs
mke2fs -q -F -t ext4 /journal-fixture.ext4 32M
if bash /check-filesystem /journal-fixture.ext4 /rootfs >/journal-check.log 2>&1; then
    echo 'FAIL accepted journaled fixture' >&2
    exit 1
fi
grep -q 'FAIL root image has a journal' /journal-check.log
rm /journal-fixture.ext4 /journal-check.log
mount -o loop,ro,noload /images/root.ext4 /rootfs
trap 'umount /rootfs' EXIT
test "$(getcap /rootfs/metadata-test/cap)" = '/rootfs/metadata-test/cap cap_net_bind_service=ep'
getfacl -cn /rootfs/metadata-test/cap >/actual
printf 'user::rw-\nuser:12345:r--\ngroup::r--\nmask::r--\nother::r--\n\n' >/expected
diff -u /expected /actual
getfacl -cn /rootfs/metadata-test/dir >/actual
printf 'user::rwx\ngroup::r-x\nother::r-x\ndefault:user::rwx\ndefault:user:12345:r-x\ndefault:group::r-x\ndefault:mask::r-x\ndefault:other::r-x\n\n' >/expected
diff -u /expected /actual
bash /check-filesystem /images/root.ext4 /rootfs
test "$(blkid -s LABEL -o value /images/root.ext4)" = sbxr-root
findmnt -no OPTIONS /rootfs | grep -Eq '(^|,)ro(,|$)'
echo 'PASS mounted ext4 capabilities, ACLs, label, journal and read-only state'
SH
