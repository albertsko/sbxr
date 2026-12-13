#!/usr/bin/env bash
set -euo pipefail

# The inventory covers the installed filesystem, not superseded base layers.
cd -- "$1"
blob() {
	[[ $1 =~ ^sha256:[0-9a-f]{64}$ ]]
	tar -xOf image.tar "blobs/sha256/${1#sha256:}" >"$2"
	printf '%s  %s\n' "${1#sha256:}" "$2" | sha256sum -c - >/dev/null
}

digest="$(tar -xOf image.tar index.json |
	jq -er '.manifests | select(length == 1) | .[0].digest')"
blob "$digest" manifest.json
layer="$(jq -er '.layers | if length == 1 then .[0].digest else error("expected one flattened layer") end' manifest.json)"
config="$(jq -er '.config.digest' manifest.json)"
blob "$config" config.json
jq -e 'if .os == "linux" and (.rootfs.diff_ids | length) == 1
	and .config.Cmd == ["/sbin/init"] and .config.StopSignal == "SIGRTMIN+3"
	and (.config.Env | index("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"))
	then true else error("unexpected sbxr-docker image config") end' config.json >/dev/null
blob "$layer" layer.tar.gz
for file in packages.tsv sources.tsv notices.tsv notices.tar.gz; do
	tar -xzOf layer.tar.gz "usr/share/sbxr-$file" >"$file"
	test -s "$file"
done

paste sources.tsv notices.tsv |
	awk -F '\t' -v digest="$digest" 'NF != 7 || $4 == "" || $5 == "" || $6 == "" || $7 == "" {exit 1} {print $0 "\t" digest}' >inventory.tsv
cut -f1-3 inventory.tsv | cmp - packages.tsv
LC_ALL=C sort -c inventory.tsv
mv inventory.tsv sources.tsv
rm manifest.json config.json layer.tar.gz notices.tsv
printf '%s\n' "$digest" >digest
