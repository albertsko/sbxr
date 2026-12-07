#!/usr/bin/env bash
# shellcheck disable=SC2016 # Match literal Dockerfile variables and commands.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

# shellcheck disable=SC1091
source scripts/_lib.sh

fold_instructions() {
	awk '{ continued=sub(/\\$/, ""); printf "%s%s", $0, continued ? " " : "\n" }' "$1"
}

check_notices() {
	local commands removal
	! grep -Eq 'snapshot[.]ubuntu[.]com' <<<"$1" || die 'Dockerfile uses an Ubuntu snapshot'
	commands=$(awk '{ gsub(/&&|\|\||;|\|/, "\n"); print }' <<<"$1")
	removal='^[[:space:]]*(RUN[[:space:]]+)?rm[[:space:]]+(.+[[:space:]])?'
	removal+='["'\'']?/usr/share/doc(/|["'\'']|[[:space:]]|$)'
	! grep -Eq "$removal" <<<"$commands" ||
		die 'Dockerfile uses an Ubuntu snapshot or removes package notices'
}

[[ -s images/Dockerfile ]] || die 'images/Dockerfile missing or empty'
grep -Fxq 'FROM ${UBUNTU_IMAGE}' images/Dockerfile
grep -Fq 'RUN export DEBIAN_FRONTEND=noninteractive' images/Dockerfile || die 'apt frontend is interactive'
instructions=$(fold_instructions images/Dockerfile)
check_notices "$instructions"
! grep -Eq 'apt-get install[^;&]*[[:alnum:].+-]+=[[:alnum:]]' <<<"$instructions" ||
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
cat >"$tmp/delete-notices" <<'EOF'
RUN rm -rf \
    /usr/share/doc/*
EOF
if (check_notices "$(fold_instructions "$tmp/delete-notices")") >"$tmp/output" 2>&1; then
	die 'accepted a multiline package-notice deletion'
fi
grep -Fq 'removes package notices' "$tmp/output"
for separator in '&&' '||' ';' '|'; do
	printf 'RUN rm -rf /var/lib/apt/lists/* \\\n    %s test -s /usr/share/doc/docker-ce/copyright\n' \
		"$separator" >"$tmp/read-notices"
	check_notices "$(fold_instructions "$tmp/read-notices")"
	printf 'RUN true %s rm -rf \\\n    "/usr/share/doc/*"\n' "$separator" >"$tmp/delete-notices"
	if (check_notices "$(fold_instructions "$tmp/delete-notices")") >"$tmp/output" 2>&1; then
		die "accepted package-notice deletion after $separator"
	fi
	grep -Fq 'removes package notices' "$tmp/output"
done

cat >"$tmp/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$IMAGE_TEST_ARGS"
EOF
chmod +x "$tmp/docker"
export IMAGE_TEST_ARGS="$tmp/args"
export PATH="$tmp:$PATH"
cat >"$tmp/dpkg-query" <<'EOF'
#!/usr/bin/env bash
printf 'z-pkg\t2\tz-source\na-pkg\t1\ta-source\n'
exit "$IMAGE_TEST_QUERY_STATUS"
EOF
chmod +x "$tmp/dpkg-query"
inventory=$(awk '/dpkg-query|LC_ALL=C sort|test -s \/usr\/share\/sbxr\/packages.tsv/ {
    sub(/^[[:space:]]*&& /, ""); sub(/[[:space:]]*\\$/, "");
    printf "%s%s", separator, $0; separator=" && "
}' images/Dockerfile)
export IMAGE_TEST_DIR="$tmp"
inventory=${inventory//\/usr\/share\/sbxr/\"\$IMAGE_TEST_DIR\"}
if IMAGE_TEST_QUERY_STATUS=1 sh -ec "$inventory"; then
	die 'accepted a partial failed package query'
fi
[[ ! -e "$tmp/packages.tsv" ]] || die 'published a partial package manifest'
IMAGE_TEST_QUERY_STATUS=0 sh -ec "$inventory"
printf 'a-pkg\t1\ta-source\nz-pkg\t2\tz-source\n' >"$tmp/want-packages"
diff -u "$tmp/want-packages" "$tmp/packages.tsv"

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
UBUNTU_IMAGE=test-ubuntu DOCKERFILE_SYNTAX=test-syntax /bin/bash tasks/image/build --arch arm64
grep -Fxq 'linux/arm64' "$tmp/args"
grep -Fxq -- '--load' "$tmp/args"
UBUNTU_IMAGE=test-ubuntu DOCKERFILE_SYNTAX=test-syntax bash tasks/image/build --arch arm64 --provenance=max
grep -Fxq -- '--provenance=mode=max' "$tmp/args"
printf 'PASS default image contract and build arguments\n'
