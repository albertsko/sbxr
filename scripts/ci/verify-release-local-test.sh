#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
root=$PWD
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir "$tmp/bin"
go build -o "$tmp/sbxr-build" ./cmd/sbxr-build
export REAL_BUILD="$tmp/sbxr-build"
cat >"$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$1 $2" in
'run view')
	if [[ ${@: -1} == jobs ]]; then
		cat "$FIXTURE/jobs.json"
	else
		cat "$FIXTURE/run.json"
	fi
	;;
'api repos/albertsko/sbxr/actions/runs/123') cat "$FIXTURE/api.json" ;;
'api repos/albertsko/sbxr/git/ref/tags/'*)
	[[ -f $FIXTURE/ref.json ]] || exit 1
	cat "$FIXTURE/ref.json"
	;;
'api repos/albertsko/sbxr/git/tags/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa')
	[[ ! -f $FIXTURE/outer-tag.json ]] || { cat "$FIXTURE/outer-tag.json"; exit 0; }
	cat "$FIXTURE/tag.json"
	;;
'api repos/albertsko/sbxr/git/tags/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb')
	cat "$FIXTURE/tag.json"
	;;
'run download')
	[[ $3 == 123 ]] || exit 2
	dest="${@: -1}"
	mkdir -p "$dest"
	cp "$FIXTURE/candidate/"* "$dest/"
	touch "$FIXTURE/downloaded"
	;;
*) exit 2 ;;
esac
STUB
cat >"$tmp/bin/uname" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
echo 'Darwin arm64'
STUB
cat >"$tmp/bin/go" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == build && $2 == -o && $4 == ./cmd/sbxr-build ]] || exit 2
cp "$REAL_BUILD" "$3"
STUB
cat >"$tmp/bin/mise" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == run && $2 == test:quickstart ]] || exit 2
[[ $3 != prepare ]] || { touch "$FIXTURE/cache"; exit 0; }
[[ -f $FIXTURE/cache && -f $3 && $4 =~ ^[0-9a-f]{64}$ ]] || exit 1
touch "$FIXTURE/executed"
STUB
for stub in gh uname go mise; do
	sed "1s|.*|#!$BASH|" "$tmp/bin/$stub" >"$tmp/stub"
	mv "$tmp/stub" "$tmp/bin/$stub"
done
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH"
status=0
for scenario in good wrong-workflow wrong-event wrong-commit failed wrong-repo wrong-run wrong-tag \
	waiting waiting-failed waiting-missing waiting-cancelled waiting-skipped completed-failed-job \
	missing-matrix missing-check in_progress queued no-tag tag-mismatch lightweight annotated nested-annotated \
	noncommit tag-depth; do
	export FIXTURE="$tmp/$scenario"
	mkdir -p "$FIXTURE/candidate"
	archives='{}'
	for target in darwin_arm64 linux_amd64 linux_arm64; do
		name="sbxr_1.2.3_$target.tar.gz"
		printf '%s\n' "$target" >"$FIXTURE/candidate/$name"
		digest=$(shasum -a 256 "$FIXTURE/candidate/$name" | cut -d ' ' -f 1)
		archives=$(jq -cn --argjson archives "$archives" --arg name "$name" --arg digest "$digest" \
			'$archives + {($name):$digest}')
		printf '%s  %s\n' "$digest" "$name" >>"$FIXTURE/candidate/checksums.txt"
	done
	digest=$(jq -r '."sbxr_1.2.3_darwin_arm64.tar.gz"' <<<"$archives")
	printf '  url "%s"\n  sha256 "%s"\n  version "1.2.3"\n' \
		'https://github.com/albertsko/sbxr/releases/download/v1.2.3/sbxr_1.2.3_darwin_arm64.tar.gz' \
		"$digest" >"$FIXTURE/candidate/sbxr.rb"
	digest=$(shasum -a 256 "$FIXTURE/candidate/sbxr.rb" | cut -d ' ' -f 1)
	commit=0123456789012345678901234567890123456789
	jq -n --argjson archives "$archives" --arg digest "$digest" --arg commit "$commit" \
		'{version:"1.2.3",tag:"v1.2.3",archives:$archives,formula_sha256:$digest,
		commit:$commit,run:"123",signer:"linux-rcodesign"}' >"$FIXTURE/candidate/record.json"
	printf 'sha256:%s  ghcr.io/albertsko/sbxr-guest:v1.2.3\nsha256:%s  ghcr.io/albertsko/sbxr-guest:v1.2.3-source\n' \
		"$digest" "$digest" >"$FIXTURE/candidate/guest-checksums.txt"
	for file in linux-{amd64,arm64}/{kernel,root.ext4}; do
		printf '%s  %s\n' "$digest" "$file" >>"$FIXTURE/candidate/guest-checksums.txt"
	done
	guest_sha=$(shasum -a 256 "$FIXTURE/candidate/guest-checksums.txt" | cut -d ' ' -f 1)
	jq --arg hash "$digest" --arg sum "$guest_sha" \
		'. + {guest_digest:("sha256:"+$hash),source_digest:("sha256:"+$hash),guest_checksums_sha256:$sum,
		guest_hashes:({"linux-amd64/kernel":$hash,"linux-amd64/root.ext4":$hash,
		"linux-arm64/kernel":$hash,"linux-arm64/root.ext4":$hash})}' \
		"$FIXTURE/candidate/record.json" >"$FIXTURE/candidate/new.json"
	mv "$FIXTURE/candidate/new.json" "$FIXTURE/candidate/record.json"
	path=.github/workflows/release.yml event=push conclusion=success repo=albertsko/sbxr run=123 tag=v1.2.3
	run_status=completed
	case "$scenario" in
	waiting*) run_status=waiting conclusion="" ;;
	in_progress | queued) run_status=$scenario conclusion="" ;;
	esac
	jq -n '{jobs: (["check / lint", "check / test", "check / build", "check / keychain",
		"payload (amd64, ubuntu-24.04)", "payload (arm64, ubuntu-24.04-arm)",
		"assemble", "verify-darwin", "verify-linux"] | map({name:.,status:"completed",conclusion:"success"}))}' \
		>"$FIXTURE/jobs.json"
	filter='.'
	case "$scenario" in
	waiting-failed | completed-failed-job) filter='.jobs[-1].conclusion = "failure"' ;;
	waiting-missing) filter='del(.jobs[-1])' ;;
	waiting-cancelled) filter='.jobs[-1].conclusion = "cancelled"' ;;
	waiting-skipped) filter='.jobs[-1].conclusion = "skipped"' ;;
	missing-matrix) filter='del(.jobs[5])' ;;
	missing-check) filter='del(.jobs[3])' ;;
	esac
	jq "$filter" "$FIXTURE/jobs.json" >"$FIXTURE/filtered.json"
	mv "$FIXTURE/filtered.json" "$FIXTURE/jobs.json"
	case "$scenario" in
	wrong-workflow) path=.github/workflows/check.yml ;;
	wrong-event) event=workflow_dispatch ;;
	wrong-commit) commit=1123456789012345678901234567890123456789 ;;
	failed) conclusion=failure ;;
	wrong-repo) repo=other/sbxr ;;
	wrong-run) run=124 ;;
	wrong-tag) tag=v1.2.4 ;;
	esac
	jq -n --arg event "$event" --arg commit "$commit" --arg conclusion "$conclusion" --arg tag "$tag" \
		--argjson run "$run" --arg repo "$repo" --arg status "$run_status" \
		'{databaseId:$run,event:$event,headBranch:$tag,headSha:$commit,status:$status,conclusion:$conclusion,
		workflowName:"Release",url:("https://github.com/"+$repo+"/actions/runs/"+($run|tostring))}' >"$FIXTURE/run.json"
	jq -n --arg path "$path" --arg repo "$repo" --arg commit "$commit" --arg event "$event" \
		--arg tag "$tag" --argjson run "$run" \
		'{id:$run,path:$path,repository:{full_name:$repo},head_sha:$commit,event:$event,head_branch:$tag}' \
		>"$FIXTURE/api.json"
	jq -n --arg commit "$commit" --arg tag "$tag" \
		'{ref:("refs/tags/"+$tag),object:{type:"commit",sha:$commit}}' >"$FIXTURE/ref.json"
	case "$scenario" in
	no-tag) rm "$FIXTURE/ref.json" ;;
	tag-mismatch)
		jq '.object.sha = "ffffffffffffffffffffffffffffffffffffffff"' "$FIXTURE/ref.json" >"$FIXTURE/ref-next.json"
		mv "$FIXTURE/ref-next.json" "$FIXTURE/ref.json"
		;;
	annotated | nested-annotated | tag-depth)
		cp "$FIXTURE/ref.json" "$FIXTURE/tag.json"
		jq '.object = {type:"tag",sha:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}' \
			"$FIXTURE/ref.json" >"$FIXTURE/ref-next.json"
		mv "$FIXTURE/ref-next.json" "$FIXTURE/ref.json"
		;;
	noncommit)
		jq '.object.type = "tree"' "$FIXTURE/ref.json" >"$FIXTURE/ref-next.json"
		mv "$FIXTURE/ref-next.json" "$FIXTURE/ref.json"
		;;
	esac
	[[ $scenario != tag-depth ]] || cp "$FIXTURE/ref.json" "$FIXTURE/tag.json"
	if [[ $scenario == nested-annotated ]]; then
		jq '.object.sha = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"' \
			"$FIXTURE/ref.json" >"$FIXTURE/outer-tag.json"
	fi
	result=0
	"$BASH" "$root/scripts/ci/verify-release-local.sh" 123 >"$FIXTURE/log" 2>&1 || result=$?
	expected=1
	case "$scenario" in good | waiting | lightweight | annotated | nested-annotated) expected=0 ;; esac
	if [[ $expected == 0 && ($result != 0 || ! -f $FIXTURE/executed) ]] ||
		[[ $expected == 1 && ($result == 0 || -f $FIXTURE/executed) ]]; then
		echo "FAIL: local verifier $scenario (status $result)" >&2
		cat "$FIXTURE/log" >&2
		status=1
	fi
	case "$scenario" in
	wrong-workflow | wrong-event | failed | wrong-repo | wrong-run | waiting-* | completed-failed-job | \
		missing-matrix | missing-check | in_progress | queued | no-tag | tag-mismatch | noncommit | tag-depth)
		if [[ -f $FIXTURE/downloaded ]]; then
			echo "FAIL: $scenario downloaded before run validation" >&2
			status=1
		fi
		;;
	good | waiting | lightweight | annotated | nested-annotated)
		if ! grep -q "Verifying tag v1.2.3, commit $commit, run https://github.com/albertsko/sbxr/actions/runs/123" \
			"$FIXTURE/log"; then
			echo 'FAIL: verified identity was not displayed' >&2
			status=1
		fi
		;;
	esac
done
printf 'verify-release-local-test: status=%s\n' "$status"
exit "$status"
