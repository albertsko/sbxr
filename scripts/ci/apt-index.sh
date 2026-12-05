#!/usr/bin/env bash
set -euo pipefail

case "$SUITE" in
jammy) pin=LIBKRUN_LINUX_APT_SNAPSHOT ;;
resolute) pin=UBUNTU_SNAPSHOT ;;
*) exit 1 ;;
esac
stamp="$(mise config get "env.$pin")"
[[ "$stamp" =~ ^[0-9]{8}T[0-9]{6}Z$ ]]
printf 'stamp=%s\n' "$stamp" >>"$GITHUB_OUTPUT"
printf 'dir=%s\n' \
	"${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/apt-snapshot/$SUITE-snapshot.ubuntu.com/$stamp" >>"$GITHUB_OUTPUT"
