#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fetch=(curl -fsSL --proto '=https' --retry 3)

case $1 in
kernel)
	current=$KERNEL_VERSION
	version=$("${fetch[@]}" https://www.kernel.org/releases.json |
		jq -er --arg series "${current%.*}." '
			.releases[] | select(.moniker == "longterm" and .iseol == false)
			| .version | select(startswith($series))')
	;;
libkrun)
	current=$LIBKRUN_VERSION
	repo=containers/libkrun
	version=$(gh api "repos/$repo/releases/latest" |
		jq -er 'select(.draft == false and .prerelease == false) | .tag_name | capture("^v(?<version>1\\.[0-9]+\\.[0-9]+)$").version')
	;;
*) exit 1 ;;
esac
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
if [[ $version == "$current" ]]; then
	echo "$1 is current at $version"
	exit 0
fi
printf '%s\n' "$current" "$version" | sort -VC

case $1 in
kernel)
	url="https://cdn.kernel.org/pub/linux/kernel/v${version%%.*}.x/linux-$version.tar"
	"${fetch[@]}" "$url.xz" -o "$work/linux.tar.xz"
	"${fetch[@]}" "$url.sign" -o "$work/linux.tar.sign"
	# Stable maintainers listed at https://www.kernel.org/signature.html.
	export GNUPGHOME="$work/gnupg"
	mkdir -m 700 "$GNUPGHOME"
	gpg --batch --auto-key-locate clear,wkd --locate-keys gregkh@kernel.org sashal@kernel.org
	gpg --export 647F28654894E3BD457199BE38DBBDC86092693E E27E5D8A3403A2EF66873BBCDEA66FF797772CDC >"$work/stable.gpg"
	xz -dc "$work/linux.tar.xz" | gpgv --keyring "$work/stable.gpg" "$work/linux.tar.sign" -
	pin=$(sha256sum "$work/linux.tar.xz" | cut -d ' ' -f1)
	;;
libkrun)
	# Upstream uses lightweight tags. Compare the release API commit with a fresh Git checkout.
	pin=$(gh api "repos/$repo/commits/v$version" --jq .sha)
	[[ $pin =~ ^[a-f0-9]{40}$ ]]
	git clone --quiet --depth 1 --branch "v$version" "https://github.com/$repo.git" "$work/src"
	test "$(git -C "$work/src" rev-parse "refs/tags/v$version^{commit}")" = "$pin"
	test "$(git -C "$work/src" rev-parse HEAD)" = "$pin"
	printf '%s  %s\n' "$LIBKRUN_LICENSE_SHA256" "$work/src/LICENSE" | sha256sum -c -
	# The native build has no patch step. Do not silently test an unpatched tree.
	patch=$(find libkrun -type f \( -name '*.patch' -o -name '*.diff' \) -print -quit)
	if [[ -n $patch ]]; then
		echo 'Add patch application to tasks/libkrun before updating.' >&2
		exit 1
	fi
	;;
esac
printf 'version=%s\npin=%s\n' "$version" "$pin" >>"$GITHUB_OUTPUT"
