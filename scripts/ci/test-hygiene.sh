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
if [[ $1 == ls-files && $* == *'*.md'* ]]; then
	exit 23
fi
exec "$REAL_GIT" "$@"
EOF
chmod +x "$temporary/shim/git"

status=0
for interpreter in /bin/bash bash; do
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
		printf 'PASS %s %s\n' "$interpreter" "$fixture"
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
	else
		printf 'PASS %s tab filename\n' "$interpreter"
	fi
	result=0
	PATH="$temporary/shim:$PATH" "$interpreter" "$root/scripts/ci/hygiene.sh" || result=$?
	if [[ $result != 23 ]]; then
		printf 'FAIL %s enumeration: expected 23, got %s\n' "$interpreter" "$result"
		status=1
		continue
	fi
	printf 'PASS %s enumeration\n' "$interpreter"
done
exit "$status"
