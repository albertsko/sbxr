#!/usr/bin/env bash
set -euo pipefail
umask 022
[[ $# == 1 || ($# == 2 && $2 == --verify-signature) ]] || {
	echo 'usage: stage.sh NEW_DIR [--verify-signature]' >&2
	exit 2
}
target=$1
scripts=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/guest-kernel/source-pin.sh
# shellcheck disable=SC1091
source "$scripts/source-pin.sh"
readonly signer=647F28654894E3BD457199BE38DBBDC86092693E
[[ $GUEST_LINUX_VERSION =~ ^6[.]18[.][0-9]+$ ]] || {
	echo 'only Linux 6.18.y is supported' >&2
	exit 1
}
[[ ! -e $target && ! -L $target ]] || {
	echo "source directory already exists: $target" >&2
	exit 1
}
mkdir "$target"
cd "$target"
fetch() {
	curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' --retry 3 "$1" -o "$2"
}
url="https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-${GUEST_LINUX_VERSION}.tar.xz"
fetch "$url" linux.tar.xz
printf '%s  %s\n' "$GUEST_LINUX_SHA256" linux.tar.xz | shasum -a 256 -c - || {
	echo 'kernel source checksum mismatch' >&2
	exit 1
}
if [[ ${2:-} == --verify-signature ]]; then
	fetch "${url%.xz}.sign" linux.tar.sign
	mkdir -m 700 keyhome
	trap 'rm -rf keyhome' EXIT
	xz -dc linux.tar.xz | gpgv --homedir "$PWD/keyhome" --keyring "$scripts/stable.gpg" \
		--status-fd 1 linux.tar.sign - >signature.status
	awk -v signer="$signer" \
		'$1 == "[GNUPG:]" && $2 == "VALIDSIG" && $NF == signer { valid++ } END { exit valid != 1 }' \
		signature.status || {
		echo 'kernel source signer fingerprint mismatch' >&2
		exit 1
	}
	printf 'Verified kernel source signer: %s\n' "$signer"
fi
mkdir src
tar -xJf linux.tar.xz -C src --strip-components=1
