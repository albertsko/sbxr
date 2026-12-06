#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/scripts/libkrun" "$tmp/.github/workflows"
cp scripts/libkrun/changed.sh "$tmp/scripts/libkrun/"
cp scripts/_lib.sh "$tmp/scripts/"
cp .github/workflows/{libkrun,guest-kernel}.yml "$tmp/.github/workflows/"
cp mise.toml "$tmp/"
git -C "$tmp" init -q
git -C "$tmp" config user.name Fixture
git -C "$tmp" config user.email fixture@example.invalid
git -C "$tmp" config commit.gpgSign false
git -C "$tmp" config tag.gpgSign false
git -C "$tmp" add .
git -C "$tmp" -c core.hooksPath=/dev/null commit -qm base
base=$(git -C "$tmp" rev-parse HEAD)
status=0
for producer in guest-kernel libkrun; do
	patterns=$(awk '/paths: &paths/ { active=1; next } /pull_request:/ { active=0 }
		active && $1 == "-" { print $2 }' ".github/workflows/$producer.yml")
	# The kernel workflow is intentionally unfiltered, including candidate boot inputs.
	if [[ $producer == guest-kernel ]] && ! grep -Eq '^[[:space:]]+paths(-ignore)?:' \
		.github/workflows/guest-kernel.yml; then
		patterns='*'
	fi
	inputs="scripts/ci/$producer-fixture.sh internal/host/vmm/symbols.go go.mod go.sum cmd/sbxr/main.go"
	[[ $producer != guest-kernel ]] || inputs="mise.toml go.mod go.sum cmd/sbxr-build/main.go
internal/build/kernel/fixture.go internal/build/initramfs/fixture.go scripts/guest-kernel/config/common.config
scripts/guest-kernel/source-pin.sh scripts/guest-kernel/build.sh scripts/guest-kernel/stage.sh
scripts/guest-kernel/stable.gpg scripts/guest-kernel/config/amd64.defconfig scripts/guest-kernel/config/arm64.defconfig
scripts/ci/guest-kernel-parity.sh scripts/ci/guest-kernel-sections.sh scripts/ci/guest-kernel-install.sh
scripts/ci/enable-kvm.sh scripts/ci/start-user-systemd.sh
tasks/test-vm tasks/image/build images/Dockerfile internal/host/guestproxytest/kernel_vm_test.go
e2e/testdata/kernel/check.sh e2e/testdata/kernel/accept.sh"
	for input in $inputs; do
		matched=false
		while IFS= read -r pattern; do
			# shellcheck disable=SC2053
			[[ $input != $pattern ]] || matched=true
		done <<<"$patterns"
		if [[ $matched != true ]]; then
			echo "FAIL: $producer workflow skips $input" >&2
			status=1
		fi
	done
	[[ $producer == libkrun ]] || continue
	for pattern in $patterns; do
		[[ $pattern != mise.toml ]] || continue
		input=${pattern//\*/fixture}
		inputs="$inputs $input"
	done
	for input in $inputs; do
		mkdir -p "$tmp/$(dirname "$input")"
		printf '\n# fixture\n' >>"$tmp/$input"
		git -C "$tmp" add .
		git -C "$tmp" -c core.hooksPath=/dev/null commit -qm fixture
		actual=$("$BASH" "$tmp/scripts/libkrun/changed.sh" "$base")
		if [[ $actual != true ]]; then
			echo "FAIL: libkrun changed gate skips $input" >&2
			status=1
		fi
		git -C "$tmp" reset --hard -q "$base"
	done
done
for pin in go rust min_version LIBKRUN_SHA256_LINUX_AMD64; do
	want=true
	[[ $pin != LIBKRUN_SHA256_LINUX_AMD64 ]] || want=false
	awk -v pin="$pin" '$1 == pin {
		start = index($0, "=")
		value = substr($0, start)
		sub(/"[^"]*"/, "\"0.0.0\"", value)
		$0 = substr($0, 1, start - 1) value
	} { print }' \
		mise.toml >"$tmp/mise.toml"
	# Missing tools must fail the fixture too, before they are configured.
	grep -qF "$pin =" "$tmp/mise.toml" || printf '%s = "0.0.0"\n' "$pin" >>"$tmp/mise.toml"
	git -C "$tmp" add .
	git -C "$tmp" -c core.hooksPath=/dev/null commit -qm pin
	actual=$("$BASH" "$tmp/scripts/libkrun/changed.sh" "$base")
	if [[ $actual != "$want" ]]; then
		echo "FAIL: libkrun changed gate: $pin got $actual, want $want" >&2
		status=1
	fi
	git -C "$tmp" reset --hard -q "$base"
done
printf 'producer-inputs-test: status=%s\n' "$status"
exit "$status"
