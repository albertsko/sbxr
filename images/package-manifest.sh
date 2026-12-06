#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/packages.env"

# dpkg-query, not Bash, expands the package fields.
# shellcheck disable=SC2016
query() {
	if [[ "${1:-}" == - ]]; then
		cat
		return
	fi
	local format='Package: ${Package}\nVersion: ${Version}\nArchitecture: ${Architecture}\n'
	format+='Source: ${source:Package}\nSource-Version: ${source:Version}\n'
	format+='Built-Using: ${Built-Using}\nStatus: ${Status}\n\n'
	dpkg-query --admindir="${1:-/var/lib/dpkg}" -W -f "$format"
}

printf 'binary\tversion\tarch\tsource\tsource_version\tbuilt_using\torigin\n'
query "$@" | awk \
	-v ce="$DOCKER_CE_VERSION" -v cli="$DOCKER_CE_CLI_VERSION" \
	-v containerd="$CONTAINERD_IO_VERSION" -v buildx="$DOCKER_BUILDX_PLUGIN_VERSION" '
BEGIN {
	OFS = "\t"
	vendor["docker-ce"] = ce
	vendor["docker-ce-cli"] = cli
	vendor["containerd.io"] = containerd
	vendor["docker-buildx-plugin"] = buildx
}
function emit(    origin, name) {
	if (field["Status"] !~ / ok installed$/) {
		delete field
		return
	}
	name = field["Package"]
	if (name == "" || field["Version"] == "" || field["Architecture"] == "" ||
	    field["Source"] == "" || field["Source-Version"] == "") {
		print "incomplete installed package identity" > "/dev/stderr"
		exit 1
	}
	origin = "ubuntu"
	if (name in vendor) {
		if (field["Version"] != vendor[name]) {
			print "unapproved Docker version: " name " " field["Version"] > "/dev/stderr"
			exit 1
		}
		origin = "docker"
	}
	print name, field["Version"], field["Architecture"], field["Source"],
	      field["Source-Version"], field["Built-Using"], origin
	delete field
}
/^$/ { emit(); next }
/^[ \t]/ {
	gsub(/[ \t]+/, " ")
	sub(/^ /, "")
	field[key] = field[key] " " $0
	next
}
{
	key = $0
	sub(/:.*/, "", key)
	sub(/^[^:]*:[ \t]*/, "")
	gsub(/[ \t]+/, " ")
	sub(/ $/, "")
	field[key] = $0
}
END { if ("Status" in field) emit() }
' | LC_ALL=C sort
