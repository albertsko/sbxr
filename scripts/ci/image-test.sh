#!/usr/bin/env bash
# shellcheck disable=SC2016 # Match literal Dockerfile variables and commands.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

# shellcheck disable=SC1091
source scripts/_lib.sh

[[ -s images/Dockerfile ]] || die 'images/Dockerfile missing or empty'
grep -Fxq 'FROM ${UBUNTU_IMAGE}' images/Dockerfile
! grep -Eq 'snapshot[.]ubuntu[.]com|rm .* /usr/share/doc|rm .*/usr/share/doc' images/Dockerfile ||
	die 'Dockerfile uses an Ubuntu snapshot or removes package notices'
install=$(awk '{ sub(/\\$/, ""); printf "%s ", $0 }' images/Dockerfile)
! grep -Eq 'apt-get install[^;&]*[[:alnum:].+-]+=[[:alnum:]]' <<<"$install" ||
	die 'Dockerfile pins apt package versions'
grep -Fq '/usr/share/sbxr/packages.tsv' images/Dockerfile
grep -Fq 'LC_ALL=C sort' images/Dockerfile
grep -Fq 'test -s /usr/share/sbxr/packages.tsv' images/Dockerfile
grep -Fq 'test -s "$(command -v dockerd)"' images/Dockerfile
grep -Fxq 'COPY --chmod=0644 LICENSES.md /usr/share/sbxr/LICENSES.md' images/Dockerfile
grep -Fxq 'ENTRYPOINT ["dockerd", "--host=unix:///var/run/docker.sock"]' images/Dockerfile
[[ -s LICENSES.md ]] || die 'LICENSES.md missing or empty'
grep -Fq 'three years' LICENSES.md
grep -Fq 'corresponding source' LICENSES.md
grep -Fq '/usr/share/sbxr/packages.tsv' LICENSES.md
grep -Fq 'upstream tags' LICENSES.md

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat >"$tmp/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$IMAGE_TEST_ARGS"
EOF
chmod +x "$tmp/docker"
export IMAGE_TEST_ARGS="$tmp/args"
export PATH="$tmp:$PATH"
for args in '--arch invalid' '--arch' '--tag' '--out' '--out=' '--tag=' '--arch=' '--unknown'; do
	result=0
	# shellcheck disable=SC2086 # Exercise separate command-line arguments.
	bash tasks/image/build $args >"$tmp/output" 2>&1 || result=$?
	[[ $result -ne 0 && ! -e "$tmp/args" ]] || die "accepted invalid arguments: $args"
	grep -Fq 'usage:' "$tmp/output"
done

UBUNTU_IMAGE=test-ubuntu DOCKERFILE_SYNTAX=test-syntax bash tasks/image/build \
	--arch amd64 --tag test-image --out "$tmp/image.tar" --sbom --provenance
cat >"$tmp/want" <<EOF
buildx
build
--file
images/Dockerfile
--platform
linux/amd64
--build-arg
UBUNTU_IMAGE=test-ubuntu
--build-arg
BUILDKIT_SYNTAX=test-syntax
--tag
test-image
--output
type=oci,dest=$tmp/image.tar
--sbom=true
--provenance=true
.
EOF
diff -u "$tmp/want" "$tmp/args"
UBUNTU_IMAGE=test-ubuntu DOCKERFILE_SYNTAX=test-syntax bash tasks/image/build --arch arm64
grep -Fxq 'linux/arm64' "$tmp/args"
grep -Fxq -- '--load' "$tmp/args"
printf 'PASS default image contract and build arguments\n'
