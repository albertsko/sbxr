#!/usr/bin/env bash
set -euo pipefail

# Only variables referenced by the original tool templates may change.
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git show HEAD:mise.toml >"$work/original.toml"
awk '
	FNR == NR {
		lines[NR] = $0
		if ($0 == "[tools]") tools = 1
		if (tools && match($0, /\{\{env\.[A-Z0-9_]+_VERSION\}\}/))
			allowed[substr($0, RSTART + 6, RLENGTH - 8)] = 1
		next
	}
	$0 != lines[FNR] {
		if (!allowed[$1] || index(lines[FNR], $1 " = \"") != 1 ||
			$0 !~ /^[A-Z0-9_]+ = "[0-9]+(\.[0-9]+)+"$/) exit 1
	}
	END { if (FNR != length(lines)) exit 1 }
' "$work/original.toml" mise.toml

old=$(awk -F'"' '/^HK_VERSION = / {print $2}' "$work/original.toml")
new=$(awk -F'"' '/^HK_VERSION = / {print $2}' mise.toml)
git show HEAD:hk.pkl | awk -v old="$old" -v new="$new" '
	/^(amends |import |min_hk_version = )/ {gsub(old, new)}
	{print}
' | cmp - hk.pkl
