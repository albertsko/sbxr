#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# Resolve the runtime before entering the intentionally incomplete checkout fixture.
perl_dir=$(dirname "$(perl -e 'print $^X')")
export PATH="$perl_dir:$PATH"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
[[ -f images/collect-sources.sh ]] || {
	echo "FAIL: exact source collector is missing" >&2
	exit 1
}
mkdir "$work/bin"
export SOURCE_FIXTURE="$work"
export PATH="$work/bin:$PATH"
cat >"$work/bin/apt-cache" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" == showsrc && "$2" == --only-source ]]
name=$3
version=1
[[ "$name" != epoch ]] || version=2:1-3
[[ ! -f "$SOURCE_FIXTURE/missing" ]] || version=99
[[ ! -f "$SOURCE_FIXTURE/missing-$name" ]] || version=99
printf 'Package: %s\nVersion: %s\nChecksums-Sha256:\n' "$name" "$version"
[[ ! -f "$SOURCE_FIXTURE/incomplete-$name" ]] || exit 0
for suffix in dsc tar.xz; do
	file="$name.$suffix"
	printf '%s' "$file" >"$SOURCE_FIXTURE/$file"
	printf ' %s %s %s\n' "$(sha256sum "$SOURCE_FIXTURE/$file" | cut -d ' ' -f1)" \
		"$(wc -c <"$SOURCE_FIXTURE/$file" | tr -d ' ')" "$file"
done
printf '\n'
SH
cat >"$work/bin/apt-get" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ "$*" == *"source --download-only --only-source "* ]]
pair="${!#}"
printf '%s\n' "$pair" >>"$SOURCE_FIXTURE/requests"
name="${pair%%=*}"
cp "$SOURCE_FIXTURE/$name.dsc" "$SOURCE_FIXTURE/$name.tar.xz" .
[[ ! -f "$SOURCE_FIXTURE/corrupt" ]] || printf broken >"$name.dsc"
SH
cat >"$work/bin/apt-helper" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" == download-file ]]
[[ "$2" != https://launchpad.net/* ]] || printf '%s\n' "$2" >>"$SOURCE_FIXTURE/launchpad-requests"
case "$2" in
https://example.test/cli.tar.gz)
	[[ "$4" == SHA256:* ]]
	cp "$SOURCE_FIXTURE/vendor-source" "$3"
	[[ ! -f "$SOURCE_FIXTURE/corrupt-vendor" ]] || printf broken >"$3"
	;;
https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/dep-a/1/dep-a_1.dsc)
	[[ "$4" == SHA256:* ]]
	cp "$SOURCE_FIXTURE/launchpad.dsc" "$3"
	;;
https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/dep-a/1/dep-a_1.tar.xz)
	[[ "$4" == SHA256:* ]]
	cp "$SOURCE_FIXTURE/launchpad.tar.xz" "$3"
	[[ ! -f "$SOURCE_FIXTURE/corrupt-launchpad" ]] || printf 'Launchpad source fixture\n' >"$3"
	;;
*)
	echo "fixture source unavailable: $2" >&2
	exit 1
	;;
esac
SH
chmod +x "$work/bin/"*
printf 'binary\tversion\tarch\tsource\tsource_version\tbuilt_using\torigin\n' >"$work/packages.tsv"
printf 'base\t1\tall\tbase\t1\t\tubuntu\n' >>"$work/packages.tsv"
printf 'binary\t2:1-3+b1\tarm64\tepoch\t2:1-3\tdep-a (= 1), dep-b (= 1)\tubuntu\n' >>"$work/packages.tsv"
printf 'package\tversion\tcomponent\trevision\tlicense\turl\tsha256\tnotice\n' >"$work/vendors.tsv"
printf 'source\tversion\tdsc_sha256\n' >"$work/launchpad-sources.tsv"
bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/sources"
printf 'base=1\ndep-a=1\ndep-b=1\nepoch=2:1-3\n' >"$work/want"
sort "$work/requests" >"$work/got"
diff -u "$work/want" "$work/got"
[[ "$(find "$work/sources/ubuntu" -type f | wc -l | tr -d ' ')" == 8 ]]
[[ ! -e "$work/launchpad-requests" ]]
touch "$work/missing"
if bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/bad"; then
	echo "FAIL: newer source accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
[[ ! -e "$work/launchpad-requests" ]]
rm "$work/missing"
touch "$work/corrupt"
if bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/bad"; then
	echo "FAIL: corrupt source accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
[[ ! -e "$work/launchpad-requests" ]]
rm "$work/corrupt"
touch "$work/incomplete-base"
if bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/bad"; then
	echo "FAIL: incomplete signed metadata accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" && ! -e "$work/launchpad-requests" ]]
rm "$work/incomplete-base"
# Only the missing Built-Using pair may use Launchpad, never a newer indexed version.
touch "$work/missing-dep-a"
printf 'launchpad source fixture\n' >"$work/launchpad.tar.xz"
cat >"$work/launchpad.dsc" <<EOF
Format: 3.0 (native)
Source: dep-a
Version: 1
Checksums-Sha256:
 $(sha256sum "$work/launchpad.tar.xz" | cut -d ' ' -f1) 25 dep-a_1.tar.xz
EOF
if bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/bad" \
	>"$work/approval-error" 2>&1; then
	echo "FAIL: unlisted Launchpad source accepted" >&2
	exit 1
fi
grep -q 'requires explicit approval in images/launchpad-sources.tsv: dep-a=1' "$work/approval-error"
[[ ! -e "$work/bad" && ! -e "$work/launchpad-requests" ]]
printf 'dep-a\t1\t%s\n' "$(sha256sum "$work/launchpad.dsc" | cut -d ' ' -f1)" >>"$work/launchpad-sources.tsv"
bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/launchpad-sources"
grep -Fx $'dep-a\t1\tlaunchpad' "$work/launchpad-sources/origins.tsv"
grep -Fx $'base\t1\tubuntu' "$work/launchpad-sources/origins.tsv"
cmp "$work/launchpad.dsc" "$work/launchpad-sources/ubuntu/dep-a_1.dsc"
cmp "$work/launchpad.tar.xz" "$work/launchpad-sources/ubuntu/dep-a_1.tar.xz"
cmp "$work/launchpad-sources.tsv" "$work/launchpad-sources/ubuntu/launchpad-sources.tsv"
(cd "$work/launchpad-sources" && sha256sum -c SHA256SUMS >/dev/null)
grep -q '  ubuntu/launchpad-sources.tsv$' "$work/launchpad-sources/SHA256SUMS"
printf '%s\n' \
	'https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/dep-a/1/dep-a_1.dsc' \
	'https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/dep-a/1/dep-a_1.tar.xz' >"$work/launchpad-want"
diff -u "$work/launchpad-want" "$work/launchpad-requests"
rm "$work/launchpad-requests"
# A pair that is also an installed package's primary source must stay index-bound.
cp "$work/packages.tsv" "$work/primary.tsv"
printf 'dep-a\t1\tarm64\tdep-a\t1\t\tubuntu\n' >>"$work/primary.tsv"
if bash images/collect-sources.sh "$work/primary.tsv" "$work/vendors.tsv" "$work/bad" \
	>"$work/primary-error" 2>&1; then
	echo "FAIL: missing primary source accepted through Launchpad" >&2
	exit 1
fi
grep -q 'exact primary source unavailable: dep-a=1' "$work/primary-error"
[[ ! -e "$work/bad" && ! -e "$work/launchpad-requests" ]]
touch "$work/corrupt-launchpad"
if bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/bad" \
	>"$work/launchpad-error" 2>&1; then
	echo "FAIL: corrupt Launchpad source accepted" >&2
	exit 1
fi
grep -q 'source digest mismatch:' "$work/launchpad-error"
[[ ! -e "$work/bad" ]]
rm "$work/corrupt-launchpad"
rm "$work/launchpad-requests"
cp "$work/launchpad.dsc" "$work/pinned.dsc"
# Invalid metadata must fail its digest check before descriptor parsing or archive downloads.
printf 'not a source descriptor\n' >"$work/launchpad.dsc"
if bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/bad" \
	>"$work/descriptor-error" 2>&1; then
	echo "FAIL: unpinned Launchpad descriptor accepted" >&2
	exit 1
fi
grep -q 'Launchpad descriptor digest mismatch: dep-a=1' "$work/descriptor-error"
[[ ! -e "$work/bad" ]]
head -n 1 "$work/launchpad-want" >"$work/descriptor-want"
diff -u "$work/descriptor-want" "$work/launchpad-requests"
mv "$work/pinned.dsc" "$work/launchpad.dsc"
sed 's/^Version: 1$/Version: 99/' "$work/launchpad.dsc" >"$work/wrong.dsc"
mv "$work/wrong.dsc" "$work/launchpad.dsc"
# Even a pinned descriptor must identify the approved source/version.
printf 'source\tversion\tdsc_sha256\ndep-a\t1\t%s\n' \
	"$(sha256sum "$work/launchpad.dsc" | cut -d ' ' -f1)" >"$work/launchpad-sources.tsv"
if bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/bad" \
	>"$work/identity-error" 2>&1; then
	echo "FAIL: wrong Launchpad version accepted" >&2
	exit 1
fi
grep -q 'Launchpad source identity mismatch: dep-a=1' "$work/identity-error"
[[ ! -e "$work/bad" ]]
rm "$work/missing-dep-a" "$work/launchpad-requests"
echo "PASS: exact Launchpad fallback and checksum rejection"
printf 'docker-ce\tunreviewed\tarm64\tdocker-ce\tunreviewed\tvendor-dep (= 1)\tdocker\n' >>"$work/packages.tsv"
if bash images/collect-sources.sh "$work/packages.tsv" "$work/vendors.tsv" "$work/bad"; then
	echo "FAIL: unreviewed Docker accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
echo "PASS: exact source collection"
# Reviewed upstream archives are sufficient under P5-T3-B1, without a packaging archive.
mkdir "$work/vendor-notices"
printf 'upstream license and notice\n' >"$work/vendor-notices/cli.txt"
printf 'upstream source\n' >"$work/vendor-source"
head -n 3 "$work/packages.tsv" >"$work/reviewed.tsv"
printf 'docker-ce-cli\treviewed\tarm64\tcli\treviewed\tvendor-a (= 1), vendor-b (= 1)\tdocker\n' \
	>>"$work/reviewed.tsv"
printf 'docker-ce-cli\treviewed\tcli\tabc123\tApache-2.0\thttps://example.test/cli.tar.gz\t%s\tvendor-notices/cli.txt\n' \
	"$(sha256sum "$work/vendor-source" | cut -d ' ' -f1)" >>"$work/vendors.tsv"
: >"$work/requests"
bash images/collect-sources.sh "$work/reviewed.tsv" "$work/vendors.tsv" "$work/reviewed-sources"
printf 'base=1\ndep-a=1\ndep-b=1\nepoch=2:1-3\nvendor-a=1\nvendor-b=1\n' >"$work/reviewed-want"
sort "$work/requests" >"$work/got"
diff -u "$work/reviewed-want" "$work/got"
cmp "$work/vendor-source" "$work/reviewed-sources/docker/cli-abc123.source"
cmp "$work/vendor-notices/cli.txt" "$work/reviewed-sources/docker/cli-abc123.NOTICE"
cmp "$work/vendors.tsv" "$work/reviewed-sources/docker/vendor-sources.tsv"
touch "$work/corrupt-vendor"
if bash images/collect-sources.sh "$work/reviewed.tsv" "$work/vendors.tsv" "$work/bad"; then
	echo "FAIL: corrupt upstream vendor source accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
rm "$work/corrupt-vendor" "$work/vendor-notices/cli.txt"
if bash images/collect-sources.sh "$work/reviewed.tsv" "$work/vendors.tsv" "$work/bad"; then
	echo "FAIL: missing upstream notice accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
echo "PASS: reviewed upstream vendor source, digest and notices"
[[ -f tasks/image/sources ]] || {
	echo "FAIL: offline source merger is missing" >&2
	exit 1
}
# A small checkout fixture supplies its own pin. Production has no pin override.
repo="$work/repo"
mkdir -p "$repo/tasks/image" "$repo/scripts/guest-kernel" "$repo/packaging"
cp tasks/image/sources "$repo/tasks/image/"
for path in images scripts/guest-kernel e2e/testdata/kernel internal cmd/sbxr-build cmd/sbxr-guest tasks/guest; do
	mkdir -p "$repo/$path"
	printf 'build input\n' >"$repo/$path/fixture"
done
for path in tasks/image/build scripts/_lib.sh go.mod go.sum mise.toml CONTRIBUTING.md LICENSE.md; do
	printf 'build input\n' >"$repo/$path"
done
cp packaging/kernel-NOTICE.txt packaging/THIRD-PARTY.md "$repo/packaging/"
printf 'kernel source fixture\n' >"$work/linux.tar.xz"
printf 'GUEST_LINUX_SHA256=%s\n' "$(sha256sum "$work/linux.tar.xz" | cut -d ' ' -f1)" \
	>"$repo/scripts/guest-kernel/source-pin.sh"
# Remove the intentionally unreviewed package before creating completed image fixtures.
head -n 3 "$work/packages.tsv" >"$work/clean.tsv"
for arch in arm64 amd64; do
	image="$work/images/linux-$arch"
	kernel="$work/kernels/linux-$arch"
	mkdir -p "$image" "$kernel"
	sed "s/arm64/$arch/g" "$work/clean.tsv" >"$image/packages.tsv"
	cp -R "$work/sources" "$image/sources"
	(cd "$image" && sha256sum packages.tsv >sources/packages.sha256)
	cp "$work/linux.tar.xz" "$kernel/linux.tar.xz"
	printf '%s kernel\n' "$arch" >"$kernel/kernel"
	printf 'CONFIG_%s=y\n' "$arch" >"$kernel/kernel.config"
	printf '6.18.fixture\n' >"$kernel/kernel.release"
	cp "$kernel/kernel" "$image/kernel"
	cp packaging/THIRD-PARTY.md "$image/"
	printf 'root\n' >"$image/root.ext4"
	printf 'boot\n' >"$image/initramfs.cpio"
	printf '{"arch":"%s","kernel_config_sha256":"%s","kernel_release":"6.18.fixture"}\n' \
		"$arch" "$(sha256sum "$kernel/kernel.config" | cut -d ' ' -f1)" >"$image/manifest.json"
	(cd "$image" && find . -type f ! -path ./SHA256SUMS -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
done
bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$work/merged"
[[ "$(find "$work/merged/ubuntu" -type f | wc -l | tr -d ' ')" == 8 ]]
[[ -f "$work/merged/packages/arm64.tsv" && -f "$work/merged/packages/amd64.tsv" ]]
[[ -f "$work/merged/packages/arm64.manifest.json" && -f "$work/merged/packages/amd64.manifest.json" ]]
cmp "$work/sources/origins.tsv" "$work/merged/packages/arm64.sources.tsv"
grep -q 'Linux 6.18.fixture' "$work/merged/kernel/arm64/NOTICE"
(cd "$work/merged" && sha256sum -c SHA256SUMS >/dev/null)
du -sh "$work/merged"
image="$work/images/linux-amd64"
cp "$image/SHA256SUMS" "$work/image-sums"
for omitted in all sources/SHA256SUMS sources/packages.sha256 sources/origins.tsv sources/ubuntu/base.dsc; do
	if [[ $omitted == all ]]; then
		grep -v '  ./sources/' "$work/image-sums" >"$image/SHA256SUMS"
	else
		grep -v "  ./$omitted\$" "$work/image-sums" >"$image/SHA256SUMS"
	fi
	if bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$work/bad"; then
		echo "FAIL: side-loaded source inventory accepted ($omitted)" >&2
		exit 1
	fi
	[[ ! -e "$work/bad" ]]
done
cp "$work/image-sums" "$image/SHA256SUMS"
# Break an input so an unfixed merger fails before reaching a recursive copy.
mv "$work/images/linux-arm64/sources/ubuntu/base.dsc" "$work/base.dsc"
ln -s "$repo/internal" "$work/input-alias"
for parent in "$repo/images" "$repo/scripts/guest-kernel" "$repo/e2e/testdata/kernel" \
	"$repo/internal" "$repo/cmd/sbxr-build" "$repo/cmd/sbxr-guest" "$repo/tasks/guest" \
	"$work/images/linux-arm64/sources/ubuntu" "$work/images/linux-arm64/sources/docker" \
	"$work/images/linux-amd64/sources/ubuntu" "$work/images/linux-amd64/sources/docker" "$work/input-alias"; do
	mkdir -p "$parent/nested"
	if bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$parent/nested/merged" \
		>"$work/overlap-error" 2>&1; then
		echo "FAIL: recursive output parent accepted: $parent" >&2
		exit 1
	fi
	grep -q 'output parent overlaps recursive input:' "$work/overlap-error" || {
		cat "$work/overlap-error" >&2
		echo "FAIL: output overlap was not rejected before reading source files" >&2
		exit 1
	}
	[[ ! -e "$parent/nested/merged" ]]
	if compgen -G "$parent/nested/merged.tmp.*" >/dev/null; then
		echo "FAIL: rejected output left staging files: $parent" >&2
		exit 1
	fi
	rmdir "$parent/nested"
done
mv "$work/base.dsc" "$work/images/linux-arm64/sources/ubuntu/base.dsc"
bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$repo/images-neighbor"
printf 'different kernel\n' >"$work/kernels/linux-amd64/kernel"
if bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$work/bad"; then
	echo "FAIL: mixed kernel accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
cp "$work/images/linux-amd64/kernel" "$work/kernels/linux-amd64/kernel"
printf 'wrong upstream\n' >"$work/kernels/linux-amd64/linux.tar.xz"
if bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$work/bad"; then
	echo "FAIL: wrong upstream pin accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
cp "$work/linux.tar.xz" "$work/kernels/linux-amd64/linux.tar.xz"
printf 'changed config\n' >>"$work/kernels/linux-amd64/kernel.config"
if bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$work/bad"; then
	echo "FAIL: mixed resolved config accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
printf 'CONFIG_amd64=y\n' >"$work/kernels/linux-amd64/kernel.config"
cp "$work/images/linux-amd64/sources/packages.sha256" "$work/receipt"
printf '%064d  packages.tsv\n' 0 >"$work/images/linux-amd64/sources/packages.sha256"
(cd "$image" && find . -type f ! -path ./SHA256SUMS -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
if bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$work/bad"; then
	echo "FAIL: unrelated package receipt accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
cp "$work/receipt" "$work/images/linux-amd64/sources/packages.sha256"
cp "$work/image-sums" "$image/SHA256SUMS"
mv "$work/images/linux-amd64/sources/ubuntu/base.dsc" "$work/base.dsc"
if bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$work/bad"; then
	echo "FAIL: incomplete source set accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
mv "$work/base.dsc" "$work/images/linux-amd64/sources/ubuntu/base.dsc"
printf 'divergent source\n' >"$work/images/linux-amd64/sources/ubuntu/base.dsc"
(cd "$work/images/linux-amd64/sources" && find ubuntu -type f -print0 | sort -z |
	xargs -0 sha256sum >SHA256SUMS)
(cd "$image" && find . -type f ! -path ./SHA256SUMS -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
if bash "$repo/tasks/image/sources" "$work/images" "$work/kernels" "$work/bad"; then
	echo "FAIL: divergent same-name source accepted" >&2
	exit 1
fi
[[ ! -e "$work/bad" ]]
echo "PASS: offline source union and candidate binding"
