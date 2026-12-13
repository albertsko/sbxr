#!/usr/bin/env bash
set -euo pipefail

set_pin() {
	mise config set --file mise.toml "env.$1" "$2"
}

[[ $VERSION =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
case $1 in
kernel)
	[[ $PIN =~ ^[a-f0-9]{64}$ ]]
	set_pin KERNEL_SHA256 "$PIN"
	name=KERNEL
	;;
libkrun)
	[[ $PIN =~ ^[a-f0-9]{40}$ ]]
	set_pin LIBKRUN_COMMIT "$PIN"
	name=LIBKRUN
	;;
*) exit 1 ;;
esac
set_pin "${name}_VERSION" "$VERSION"
