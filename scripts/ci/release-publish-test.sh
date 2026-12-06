#!/usr/bin/env bash
set -euo pipefail
printf 'release-publish interpreter: %s (%s)\n' "$BASH" "$BASH_VERSION"
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
root=$PWD
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir "$tmp/bin"
go build -o "$tmp/bin/sbxr-build" ./cmd/sbxr-build
export PATH="$tmp/bin:$PATH"
export GITHUB_SHA=0123456789012345678901234567890123456789 GITHUB_RUN_ID=123
export TAP_DEPLOY_KEY=fixture
cat >"$tmp/bin/sbxr-guest-artifact" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == publish-release && $2 == --record && $4 == --guest-layout && $6 == --source-layout ]]
[[ ! -e "$FIXTURE/source-failed" ]] || exit 1
touch "$FIXTURE/oci-published"
STUB
cat >"$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == release ]]
case "$2" in
view)
	[[ ! -e "$FIXTURE/lookup-error" ]] || { echo 'HTTP 503: service unavailable' >&2; exit 1; }
	[[ -e "$FIXTURE/release" ]] || { echo 'release not found' >&2; exit 1; }
	draft=false
	[[ ! -e "$FIXTURE/draft" ]] || draft=true
	find "$FIXTURE/assets" -type f -exec basename {} \; |
		jq -Rn --argjson draft "$draft" '[inputs | {name:.}] | {assets:.,isDraft:$draft}'
	;;
create)
	[[ -e "$FIXTURE/oci-published" ]]
	touch "$FIXTURE/create"
	[[ $3 == v1.2.3 && $4 == --verify-tag && $5 == --latest && $6 == --notes-file ]]
	touch "$FIXTURE/release"
	;;
upload)
	[[ $3 == v1.2.3 && $# == 4 ]] || { touch "$FIXTURE/forbidden"; exit 2; }
	name=${4##*/}
	[[ ! -e "$FIXTURE/assets/$name" ]] || { touch "$FIXTURE/forbidden"; exit 2; }
	cp "$4" "$FIXTURE/assets/$name"
	printf '%s\n' "$name" >>"$FIXTURE/uploads"
	[[ ! -e "$FIXTURE/corrupt" ]] || echo corrupt >"$FIXTURE/assets/$name"
	;;
download)
	[[ $3 == v1.2.3 && $4 == --pattern && $6 == --dir && $# == 7 ]]
	cp "$FIXTURE/assets/$5" "$7/$5"
	;;
*) touch "$FIXTURE/forbidden"; exit 2 ;;
esac
STUB
cat >"$tmp/bin/git" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
for-each-ref) echo 'Release fixture.' ;;
clone)
	mkdir -p "${@: -1}/Formula"
	cp "$FIXTURE/candidate/sbxr.rb" "${@: -1}/Formula/sbxr.rb"
	touch "$FIXTURE/tap"
	;;
-C) [[ $3 == rev-parse && $4 == HEAD ]]; echo fixture ;;
*) exit 2 ;;
esac
STUB
cat >"$tmp/bin/curl" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
cp "$FIXTURE/candidate/sbxr.rb" "${@: -1}"
STUB
for stub in gh git curl; do
	sed "1s|.*|#!$BASH|" "$tmp/bin/$stub" >"$tmp/stub"
	mv "$tmp/stub" "$tmp/bin/$stub"
done
chmod +x "$tmp/bin/"*
status=0
count=0
for scenario in fresh matching mismatch partial partial-mismatch post-upload invalid-candidate wrong-tag \
	extra-asset draft lookup-error source-failed; do
	count=$((count + 1))
	export FIXTURE="$tmp/$scenario"
	mkdir -p "$FIXTURE/candidate" "$FIXTURE/assets"
	candidate="$FIXTURE/candidate"
	archives='{}'
	for target in darwin_arm64 linux_amd64 linux_arm64; do
		name="sbxr_1.2.3_$target.tar.gz"
		printf '%s\n' "$target" >"$candidate/$name"
		digest=$(shasum -a 256 "$candidate/$name" | cut -d ' ' -f 1)
		archives=$(jq -cn --argjson archives "$archives" --arg name "$name" --arg digest "$digest" \
			'$archives + {($name):$digest}')
		printf '%s  %s\n' "$digest" "$name" >>"$candidate/checksums.txt"
	done
	digest=$(jq -r '."sbxr_1.2.3_darwin_arm64.tar.gz"' <<<"$archives")
	printf '  url "%s"\n  sha256 "%s"\n  version "1.2.3"\n' \
		'https://github.com/albertsko/sbxr/releases/download/v1.2.3/sbxr_1.2.3_darwin_arm64.tar.gz' \
		"$digest" >"$candidate/sbxr.rb"
	digest=$(shasum -a 256 "$candidate/sbxr.rb" | cut -d ' ' -f 1)
	jq -n --argjson archives "$archives" --arg digest "$digest" --arg commit "$GITHUB_SHA" \
		'{version:"1.2.3",tag:"v1.2.3",archives:$archives,formula_sha256:$digest,
		commit:$commit,run:"123",signer:"linux-rcodesign"}' >"$candidate/record.json"
	printf 'sha256:%s  ghcr.io/albertsko/sbxr-guest:v1.2.3\nsha256:%s  ghcr.io/albertsko/sbxr-guest:v1.2.3-source\n' \
		"$digest" "$digest" >"$candidate/guest-checksums.txt"
	for file in linux-{amd64,arm64}/{kernel,root.ext4}; do
		printf '%s  %s\n' "$digest" "$file" >>"$candidate/guest-checksums.txt"
	done
	guest_sha=$(shasum -a 256 "$candidate/guest-checksums.txt" | cut -d ' ' -f 1)
	jq --arg hash "$digest" --arg sum "$guest_sha" \
		'. + {guest_digest:("sha256:"+$hash),source_digest:("sha256:"+$hash),guest_checksums_sha256:$sum,
		guest_hashes:({"linux-amd64/kernel":$hash,"linux-amd64/root.ext4":$hash,
		"linux-arm64/kernel":$hash,"linux-arm64/root.ext4":$hash})}' "$candidate/record.json" >"$candidate/new.json"
	mv "$candidate/new.json" "$candidate/record.json"
	expected=0 uploads=7
	case "$scenario" in
	matching | mismatch | extra-asset | draft)
		touch "$FIXTURE/release"
		cp "$candidate/"* "$FIXTURE/assets/"
		uploads=0
		;;
	partial | partial-mismatch)
		touch "$FIXTURE/release"
		cp "$candidate/record.json" "$FIXTURE/assets/"
		uploads=6
		;;
	esac
	case "$scenario" in
	mismatch)
		echo wrong >"$FIXTURE/assets/checksums.txt"
		expected=1
		;;
	partial-mismatch)
		echo wrong >"$FIXTURE/assets/record.json"
		expected=1
		;;
	post-upload)
		touch "$FIXTURE/corrupt"
		expected=1
		;;
	invalid-candidate)
		echo wrong >"$candidate/sbxr.rb"
		expected=1
		;;
	wrong-tag) expected=1 ;;
	source-failed)
		touch "$FIXTURE/source-failed"
		expected=1
		;;
	lookup-error)
		touch "$FIXTURE/lookup-error"
		expected=1
		;;
	extra-asset)
		touch "$FIXTURE/assets/extra"
		expected=1
		;;
	draft)
		touch "$FIXTURE/draft"
		expected=1
		;;
	esac
	tag=v1.2.3
	[[ $scenario != wrong-tag ]] || tag=v9.9.9
	result=0
	if [[ -f "$root/scripts/ci/release-publish.sh" ]]; then
		"$BASH" "$root/scripts/ci/release-publish.sh" "$candidate" "$tag" >"$FIXTURE/log" 2>&1 || result=$?
	else
		echo 'release publisher is not implemented' >"$FIXTURE/log"
		result=1
	fi
	[[ ! -e "$FIXTURE/forbidden" ]] || {
		echo "FAIL: $scenario destructive gh call" >&2
		status=1
	}
	[[ $scenario != lookup-error || ! -e "$FIXTURE/create" ]] || {
		echo 'FAIL: lookup-error created a release' >&2
		status=1
	}
	if [[ $expected == 0 && $result != 0 || $expected == 1 && $result == 0 ]]; then
		printf 'FAIL: %s (status %s)\n' "$scenario" "$result" >&2
		cat "$FIXTURE/log" >&2
		status=1
		continue
	fi
	if [[ $expected == 1 ]]; then
		if [[ $scenario == mismatch && -e "$FIXTURE/oci-published" ]]; then
			echo 'FAIL: immutable GitHub asset collision published OCI first' >&2
			status=1
		fi
		case "$scenario" in
		mismatch | partial-mismatch | post-upload)
			grep -q 'FAILED' "$FIXTURE/log" || {
				echo "FAIL: $scenario missing checksum diagnostic" >&2
				status=1
			}
			;;
		esac
		[[ ! -e "$FIXTURE/tap" ]] || {
			echo "FAIL: $scenario published tap" >&2
			status=1
		}
		[[ $scenario == post-upload || ! -e "$FIXTURE/uploads" ]] || {
			echo "FAIL: $scenario uploaded before rejecting invalid input" >&2
			status=1
		}
		continue
	fi
	actual=0
	[[ ! -e "$FIXTURE/uploads" ]] || actual=$(wc -l <"$FIXTURE/uploads" | tr -d ' ')
	[[ $actual == "$uploads" && -e "$FIXTURE/tap" ]] || {
		echo "FAIL: $scenario uploads=$actual expected=$uploads or tap missing" >&2
		status=1
	}
	diff -r "$candidate" "$FIXTURE/assets" || status=1
	output=$(cat "$FIXTURE/log")
	[[ $output == 'release publication passed for v1.2.3' ]] || {
		echo "FAIL: $scenario unexpected success output" >&2
		cat "$FIXTURE/log" >&2
		status=1
	}
done
printf 'release-publish fixtures: %s (%s cases)\n' "$status" "$count"
exit "$status"
