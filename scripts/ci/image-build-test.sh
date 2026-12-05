#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
temporary=$(mktemp -d)
trap 'rm -rf "$temporary"' EXIT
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
