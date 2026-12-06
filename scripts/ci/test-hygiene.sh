#!/usr/bin/env bash
set -euo pipefail

root=$(git rev-parse --show-toplevel)
temporary=$(mktemp -d)
trap 'rm -rf "$temporary"' EXIT
export REAL_GIT
REAL_GIT=$(command -v git)
mkdir -p "$temporary/repo/docs" "$temporary/shim"
cd "$temporary/repo"
git init -q
touch docs/exists.md docs/check.md
git add docs

printf 'URIs: https://%s/ubuntu/\n' 'snapshot.''ubuntu.com' >bad.sources
git add bad.sources
result=0
output=$("$BASH" "$root/scripts/ci/hygiene.sh" 2>&1) || result=$?
[[ $result == 1 && $output == *'hygiene: ubuntu-archive: bad.sources:'* ]]
git rm -qf bad.sources

cat >"$temporary/fenced" <<'EOF'
```markdown
[example](missing.md)
```
EOF
cat >"$temporary/inline" <<'EOF'
An example: `[example](missing.md)`.
EOF
cat >"$temporary/tilde" <<'EOF'
~~~markdown
[example](missing.md)
~~~
EOF
cat >"$temporary/tilde_closed" <<'EOF'
~~~markdown
[example](missing.md)
~~~
[broken](missing.md)
EOF
cat >"$temporary/tilde_content" <<'EOF'
~~~markdown
~~~example
[example](missing.md)
~~~
[broken](missing.md)
EOF
cat >"$temporary/backtick_content" <<'EOF'
```markdown
```example
[example](missing.md)
```
[broken](missing.md)
EOF
printf '%s\n' '~~~markdown' '[example](missing.md)' $'~~~ \t' '[broken](missing.md)' >"$temporary/tilde_space"
printf '%s\n' '```markdown' '[example](missing.md)' $'``` \t' '[broken](missing.md)' >"$temporary/backtick_space"
printf '%s\n' '~~~' '[example](missing.md)' '~~~~' '[broken](missing.md)' >"$temporary/tilde_long_close"
printf '%s\n' '```' '[example](missing.md)' '````' '[broken](missing.md)' >"$temporary/backtick_long_close"
cat >"$temporary/tilde_short_close" <<'EOF'
~~~~
~~~
[example](missing.md)
~~~~
[broken](missing.md)
EOF
cat >"$temporary/backtick_short_close" <<'EOF'
````
```
[example](missing.md)
````
[broken](missing.md)
EOF
printf '%s\n' '[missing](missing.md)' >"$temporary/missing"
printf '%s\n' '[existing](exists.md)' >"$temporary/existing"
printf '%s\n' 'Plain text without links.' >"$temporary/plain"
cat >"$temporary/shim/git" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == ls-files && $* == *"${FAIL_PATHSPEC:-*.md}"* ]]; then
	exit 23
fi
exec "$REAL_GIT" "$@"
EOF
chmod +x "$temporary/shim/git"

overall_status=0
for interpreter in /bin/bash bash; do
	status=0
	for fixture in fenced inline tilde tilde_closed tilde_content backtick_content \
		tilde_space backtick_space tilde_long_close backtick_long_close \
		tilde_short_close backtick_short_close missing existing plain; do
		cp "$temporary/$fixture" docs/check.md
		expected=0
		case "$fixture" in
		missing | tilde_closed | *_content | *_space | *_close) expected=1 ;;
		esac
		result=0
		output=$("$interpreter" "$root/scripts/ci/hygiene.sh" 2>&1) || result=$?
		if [[ $result != "$expected" ]]; then
			printf 'FAIL %s %s: expected %s, got %s\n%s\n' "$interpreter" "$fixture" "$expected" "$result" "$output"
			status=1
			continue
		fi
		if [[ $fixture == missing && $output != *'hygiene: links: docs/check.md:1: missing.md'* ]]; then
			printf 'FAIL %s missing diagnostic: %s\n' "$interpreter" "$output"
			status=1
			continue
		fi
		if [[ ($fixture == tilde_closed || $fixture == *_space || $fixture == *_long_close) &&
			$output != 'hygiene: links: docs/check.md:4: missing.md' ]]; then
			printf 'FAIL %s %s closing diagnostic: %s\n' "$interpreter" "$fixture" "$output"
			status=1
			continue
		fi
		if [[ ($fixture == *_content || $fixture == *_short_close) &&
			$output != 'hygiene: links: docs/check.md:5: missing.md' ]]; then
			printf 'FAIL %s %s closing diagnostic: %s\n' "$interpreter" "$fixture" "$output"
			status=1
			continue
		fi
	done
	tab_file=$'docs/tab\tname.md'
	cp "$temporary/existing" "$tab_file"
	git add "$tab_file"
	result=0
	output=$("$interpreter" "$root/scripts/ci/hygiene.sh" 2>&1) || result=$?
	git rm -qf "$tab_file"
	if [[ $result != 0 || -n "$output" ]]; then
		printf 'FAIL %s tab filename: expected 0, got %s\n%s\n' "$interpreter" "$result" "$output"
		status=1
	fi
	for pathspec in '*.md' ':(glob)scripts/**'; do
		result=0
		FAIL_PATHSPEC="$pathspec" PATH="$temporary/shim:$PATH" \
			"$interpreter" "$root/scripts/ci/hygiene.sh" || result=$?
		if [[ $result != 23 ]]; then
			printf 'FAIL %s %s enumeration: expected 23, got %s\n' "$interpreter" "$pathspec" "$result"
			status=1
		fi
	done
	for fixture in stray uv_run uv_pip interpreter installer lock reference excluded_promote excluded_receipts \
		excluded_release excluded_artifacts self_file package package_extra domains \
		bytecode env_result guest_builder_package guest_builder_command; do
		path=check.txt
		content=
		expected=1
		case "$fixture" in
		guest_builder_package)
			path=mise.toml
			content='GUEST_TOOLS_PACKAGES = "python''3=1.2.3-r0"'
			expected=0
			;;
		guest_builder_command)
			path=mise.toml
			content='run = "python''3 tool"'
			;;
		stray) path=check.p'y' ;;
		uv_run) content='u''v run tool' ;;
		uv_pip) content='u''v pip install tool' ;;
		interpreter) content='python''3 tool' ;;
		installer) content='pip''x install tool' ;;
		lock) content='wheels.''lock' ;;
		reference) content='check.p''y' ;;
		self_file)
			path=scripts/ci/hygiene.sh
			content='python''3 tool'
			;;
		excluded_promote)
			path=packaging/promote.p'y'
			content='python''3'
			;;
		excluded_receipts)
			path=packaging/check-receipts.p'y'
			content='python''3'
			;;
		excluded_release)
			path=.github/workflows/release.yml
			content='pip''x'
			;;
		excluded_artifacts)
			path=.github/workflows/release-artifacts.yml
			content='pip''x'
			;;
		package)
			path=images/Dockerfile
			content="    | grep -vE '^(python""3)$' \\"
			expected=0
			;;
		package_extra)
			path=images/Dockerfile
			content='RUN python''3 tool'
			;;
		domains)
			content='pypi.org files.pythonhosted.org'
			expected=0
			;;
		bytecode | env_result)
			path=images/Dockerfile
			content="    source=\${directory%/*}/\${name%%.*}.p"'y'
			expected=0
			;;
		esac
		mkdir -p "$(dirname "$path")"
		printf '%s\n' "$content" >"$path"
		git add "$path"
		result=0
		inherited_result=0
		[[ $fixture != env_result ]] || inherited_result=2
		output=$(result=$inherited_result "$interpreter" "$root/scripts/ci/hygiene.sh" 2>&1) || result=$?
		git rm -qf "$path"
		if [[ $result != "$expected" || ($expected == 1 && $output != *'hygiene: python:'*) ||
			($expected == 0 && -n "$output") ]]; then
			printf 'FAIL %s %s: expected %s, got %s\n%s\n' "$interpreter" "$fixture" "$expected" "$result" "$output"
			status=1
			continue
		fi
	done
	for path in scripts/stray.go scripts/nested/stray.go scripts/allowed.sh scripts/nested/allowed.sh \
		scripts/café.sh scripts/café.go $'scripts/tab\tname.sh' $'scripts/tab\tname.go' \
		$'scripts/newline\nname.sh' $'scripts/newline\nname.go' \
		scripts/libkrun/unlisted/notes.txt scripts/guest-kernel/unlisted/notes.md \
		scripts/libkrun/canary/unlisted/main.c scripts/guest-kernel/config/unlisted/arm64 \
		scripts/libkrun/canary/main.c scripts/libkrun/packages.txt scripts/libkrun/bundle.mk \
		scripts/guest-kernel/config/arm64 scripts/guest-kernel/README.md scripts/libkrun/README.md \
		scripts/guest-kernel/stable.gpg scripts/guest-tools/Dockerfile \
		scripts/libkrun/bundle.mk/x.go \
		scripts/guest-kernel/stable.gpg/x.go scripts/libkrun/allowed.txt/x.go \
		scripts/guest-kernel/allowed.md/x.go scripts/allowed.sh/x.go; do
		expected=0
		case "$path" in
		*.go | */unlisted/* | scripts/libkrun/bundle.mk | scripts/libkrun/canary/main.c | scripts/libkrun/packages.txt)
			expected=1
			;;
		esac
		mkdir -p "$(dirname "$path")"
		touch "$path"
		git add "$path"
		result=0
		output=$("$interpreter" "$root/scripts/ci/hygiene.sh" 2>&1) || result=$?
		git rm -qf "$path"
		if [[ $result != "$expected" || ($expected == 0 && -n "$output") ||
			($expected == 1 && $output != "hygiene: scripts-bash-only: $path") ]]; then
			printf 'FAIL %s %s: expected %s, got %s\n%s\n' "$interpreter" "$path" "$expected" "$result" "$output"
			status=1
			continue
		fi
	done
	for path in images/vendor-notices/moby.txt images/vendor-notices/check.sh images/notes.txt; do
		expected=1
		[[ $path != images/vendor-notices/moby.txt ]] || expected=0
		mkdir -p "$(dirname "$path")"
		printf '%s\n' 'waiv''er of all liability.' >"$path"
		git add "$path"
		result=0
		output=$("$interpreter" "$root/scripts/ci/hygiene.sh" 2>&1) || result=$?
		git rm -qf "$path"
		if [[ $result != "$expected" || ($expected == 0 && -n "$output") ||
			($expected == 1 && $output != *"hygiene: stages: $path:"*) ]]; then
			printf 'FAIL %s imported notice %s: expected %s, got %s\n%s\n' \
				"$interpreter" "$path" "$expected" "$result" "$output"
			status=1
		fi
	done
	if [[ $status == 0 ]]; then
		printf 'PASS %s hygiene fixtures\n' "$interpreter"
	else
		overall_status=1
	fi
done
exit "$overall_status"
