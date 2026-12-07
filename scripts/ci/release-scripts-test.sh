#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
repo=$PWD
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
fail() {
	echo "FAIL: $*" >&2
	exit 1
}
reject() {
	local reason=$1
	shift
	if "$@" >"$temp/rejected" 2>&1; then fail "accepted $*"; fi
	grep -Fq "$reason" "$temp/rejected" || {
		cat "$temp/rejected" >&2
		fail "expected rejection: $reason"
	}
}
mkdir -p "$temp/shim" "$temp/assets" "$temp/stage/bin" "$temp/stage/libexec/sbxr" "$temp/candidate"
export FIXTURE=$temp FIXTURE_REPO=$repo REAL_GIT
REAL_GIT=$(command -v git)
cat >"$temp/shim/git" <<'GIT'
#!/usr/bin/env bash
set -euo pipefail
case $1 in
cat-file)
	[[ $PWD == "$FIXTURE_REPO" ]] || { echo 'tag check outside repository' >&2; exit 1; }
	echo "${FIXTURE_TAG_TYPE:-tag}"
	;;
rev-parse) printf '%040d\n' 1 ;;
fetch) exit 0 ;;
clone)
	[[ ${TAP_DEPLOY_KEY+x} != x ]] || { echo 'deploy key still exported' >&2; exit 1; }
	destination=${*: -1}
	eval "set -- $GIT_SSH_COMMAND"
	[[ $(find "$3" -perm 0600) == "$3" ]] || { echo 'deploy key permissions are not private' >&2; exit 1; }
	hosts=${*: -1}
	hosts=${hosts#UserKnownHostsFile=}
	grep -Fxq 'github.com fixture-host-key' "$hosts" || { echo 'missing trusted host keys' >&2; exit 1; }
	printf '%s\n' "$destination" >"$FIXTURE/tap-checkout"
	exec "$REAL_GIT" clone --quiet "$FIXTURE/tap-origin" "$destination"
	;;
-C)
	[[ $3 != push ]] || {
		[[ $# == 5 && $4 == origin && $5 == HEAD ]]
		[[ $2 == "$(cat "$FIXTURE/tap-checkout")" ]]
		jq -e '.[0][0].draft==false' "$FIXTURE/releases.json" >/dev/null
	}
	exec "$REAL_GIT" "$@"
	;;
*) exec "$REAL_GIT" "$@" ;;
esac
GIT
cat >"$temp/shim/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
[[ ${TAP_DEPLOY_KEY+x} != x ]] || { echo 'deploy key reached GitHub command' >&2; exit 1; }
echo "$1 ${2:-}" >>"$FIXTURE/gh-calls"
if [[ $1 == api ]]; then
	if [[ $2 == meta ]]; then echo 'github.com fixture-host-key'; exit; fi
	case ${*: -1} in
	repos/albertsko/sbxr/actions/runs/42) cat "$FIXTURE/run.json" ;;
	repos/albertsko/sbxr/actions/runs/42/attempts/1/jobs) cat "$FIXTURE/jobs.json" ;;
	repos/albertsko/sbxr/actions/runs/42/attempts/2/jobs) cat "$FIXTURE/retry-jobs.json" ;;
	repos/albertsko/sbxr/releases)
		assets=$(find "$FIXTURE/assets" -type f | jq -Rn '[inputs | split("/") | {name:.[-1]}]')
		jq --argjson assets "$assets" 'map(map(.assets=$assets))' "$FIXTURE/releases.json"
		;;
	*) echo "unexpected gh: $*" >&2; exit 1 ;;
	esac
	exit
fi
if [[ $1 == run && $2 == download ]]; then
	while [[ $1 != --name ]]; do shift; done
	[[ $2 == candidate-1 ]]
	while [[ $1 != --dir ]]; do shift; done
	mkdir -p "$2"
	cp "$FIXTURE/candidate/"* "$2/"
	exit
fi
if [[ $1 == release && $2 == upload ]]; then
	shift 3
	[[ $1 == --repo && $2 == albertsko/sbxr ]]
	shift 2
	cp "$@" "$FIXTURE/assets/"
	if [[ ${FIXTURE_CORRUPT_UPLOAD:-0} == 1 ]]; then printf corrupt >>"$FIXTURE/assets/record.json"; fi
	exit
fi
if [[ $1 == release && $2 == create ]]; then
	while [[ $1 != --notes-file ]]; do shift; done
	cp "$2" "$FIXTURE/release-body"
	echo '[[{"id":7,"tag_name":"v0.2.0","draft":true}]]' >"$FIXTURE/releases.json"
	exit
fi
if [[ $1 == release && $2 == edit ]]; then
	if [[ ${FIXTURE_EDIT_FAIL:-0} == 1 ]]; then echo 'fixture release edit failed' >&2; exit 1; fi
	while [[ $1 != --notes-file ]]; do shift; done
	cp "$2" "$FIXTURE/release-body"
	jq 'map(map(.draft=false))' "$FIXTURE/releases.json" >"$FIXTURE/releases.tmp"
	mv "$FIXTURE/releases.tmp" "$FIXTURE/releases.json"
	exit
fi
if [[ $1 == release && $2 == download ]]; then
	while [[ $1 != --dir ]]; do shift; done
	cp "$FIXTURE/assets/"* "$2/"
	exit
fi
echo "unexpected gh: $*" >&2
exit 1
GH
cat >"$temp/shim/uname" <<'SH'
#!/usr/bin/env bash
case $1 in -s) echo Darwin ;; -m) echo arm64 ;; esac
SH
chmod +x "$temp/shim/"*
export PATH="$temp/shim:$PATH"
export GITHUB_REPOSITORY=albertsko/sbxr GITHUB_REF=refs/tags/v0.2.0
export GITHUB_SHA=0000000000000000000000000000000000000001 GITHUB_RUN_ID=42 GITHUB_RUN_ATTEMPT=1
export SBXR_RELEASE_ATTEMPT=1
printf '#!/usr/bin/env bash\necho "sbxr version 0.2.0"\n' >"$temp/stage/bin/sbxr"
chmod +x "$temp/stage/bin/sbxr"
for file in libexec/sbxr/kernel libexec/sbxr/initramfs.cpio LICENSE.md LICENSES.md; do
	printf fixture >"$temp/stage/$file"
done
printf license >"$temp/license"
scripts/ci/collect-notices.sh "$temp/stage/THIRD-PARTY-NOTICES" "$temp/license"
for target in darwin_arm64 linux_amd64 linux_arm64; do
	lib=libkrun.so.1
	if [[ $target == darwin_arm64 ]]; then
		lib=libkrun.1.dylib
		cp "packaging/keychain-helper/v${SBXR_KEYCHAIN_HELPER_VERSION}/darwin-arm64/sbxr-keychain-helper" \
			"$temp/stage/libexec/sbxr/sbxr-keychain-helper"
	fi
	printf library >"$temp/stage/libexec/sbxr/$lib"
	tar -czf "$temp/candidate/sbxr_0.2.0_$target.tar.gz" -C "$temp/stage" .
	rm -f "$temp/stage/libexec/sbxr/$lib" "$temp/stage/libexec/sbxr/sbxr-keychain-helper"
done
for file in "linux-${GUEST_LINUX_VERSION}.tar.xz" kernel-amd64.config kernel-arm64.config \
	"e2fsprogs-${GUEST_E2FSPROGS_VERSION}.tar.xz" "crun-${GUEST_CRUN_VERSION}.tar.gz" \
	"argp-standalone-${GUEST_ARGP_STANDALONE_VERSION}.tar.gz" \
	patches-crun-0001-exec-terminal-readiness.patch patches-libkrun-0001-disable-implicit-libkrunfw-lookup.patch; do
	printf source >"$temp/candidate/$file"
done
cd "$temp/candidate"
sha=$(shasum -a 256 sbxr_0.2.0_darwin_arm64.tar.gz | cut -d ' ' -f1)
"$repo/scripts/ci/release-formula.sh" 0.2.0 "$sha" >sbxr.rb
shasum -a 256 ./*.tar.* ./*.config ./*.patch | sed 's@  ./@  @' >checksums.txt
archives=$(awk '$2 ~ /^sbxr_/ {print $2,$1}' checksums.txt | jq -Rn '[inputs|split(" ")|{(.[0]):.[1]}]|add')
sources=$(awk '$2 !~ /^sbxr_/ {print $2,$1}' checksums.txt | jq -Rn '[inputs|split(" ")|{(.[0]):.[1]}]|add')
jq -n --argjson archives "$archives" --argjson sources "$sources" \
	--arg formula "$(shasum -a 256 sbxr.rb | cut -d ' ' -f1)" --arg commit "$GITHUB_SHA" \
	'{tag:"v0.2.0",version:"0.2.0",commit:$commit,run:"42",attempt:"1",signer:"rcodesign",
	default_image_digest:("sha256:"+("a"*64)),archives:$archives,sources:$sources,formula_sha256:$formula}' >record.json
printf 'Default image: ghcr.io/albertsko/sbxr-docker:latest@%s\n' "$(jq -r .default_image_digest record.json)" \
	>release-notes.md
cp record.json "$temp/record.json"
printf '[]\n' >"$temp/releases.json"
cd "$repo"
for field in tag commit run attempt; do
	value=99
	[[ $field != tag ]] || value=v0.2.1
	[[ $field != commit ]] || value=0000000000000000000000000000000000000002
	jq --arg field "$field" --arg value "$value" '.[$field]=$value' "$temp/record.json" >"$temp/candidate/record.json"
	reject 'candidate identity mismatch' bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0
done
cp "$temp/record.json" "$temp/candidate/record.json"
max_version=999999999.999999999.999999999
[[ $(env GITHUB_REF="refs/tags/v$max_version" bash scripts/ci/release-tag.sh) == "v$max_version" ]]
bash scripts/ci/release-formula.sh "$max_version" "$sha" >"$temp/max-formula"
for version in 1000000000.2.0 0.1000000000.0 0.2.1000000000 $'0.2.0\n'; do
	reject 'release tag must be stable' env GITHUB_REF="refs/tags/v$version" \
		bash scripts/ci/release-publish.sh "$temp/candidate" "v$version"
	if bash scripts/ci/release-formula.sh "$version" "$sha" >"$temp/formula-log" 2>&1; then
		fail 'formula accepted an invalid version'
	fi
	jq --arg version "$version" '.version=$version | .tag="v"+$version' "$temp/record.json" \
		>"$temp/candidate/record.json"
	if bash scripts/ci/release-check-candidate.sh "$temp/candidate" >"$temp/check-log" 2>&1; then
		fail 'candidate checker accepted an invalid version'
	fi
done
cp "$temp/record.json" "$temp/candidate/record.json"
cp "$temp/candidate/release-notes.md" "$temp/notes"
printf 'Default image: ghcr.io/albertsko/sbxr-docker:latest@sha256:%064d\n' 0 >"$temp/candidate/release-notes.md"
reject 'release notes image digest mismatch' bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0
[[ ! -e $temp/gh-calls ]] || fail 'release notes mismatch reached GitHub'
cp "$temp/notes" "$temp/candidate/release-notes.md"
printf '[[{"id":7,"tag_name":"v0.2.0","draft":false,"assets":[{"name":"unexpected.txt"}]}]]\n' >"$temp/releases.json"
printf unexpected >"$temp/assets/unexpected.txt"
reject 'unexpected release asset' bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0
rm "$temp/assets/unexpected.txt"

# The tap transport is local, but its clone, commits and pushes are real git operations.
"$REAL_GIT" init -q --bare "$temp/tap-origin"
"$REAL_GIT" clone -q "$temp/tap-origin" "$temp/tap-seed" 2>"$temp/clone.log"
"$REAL_GIT" -C "$temp/tap-seed" -c user.name=Fixture -c user.email=fixture@example.com \
	-c commit.gpgsign=false commit -qm initial --allow-empty
"$REAL_GIT" -C "$temp/tap-seed" push -q origin HEAD
export TAP_DEPLOY_KEY=fixture
printf '[]\n' >"$temp/releases.json"
# Candidate validation invokes go. Assert that the tap key never reaches it.
export REAL_GO
REAL_GO=$(command -v go)
cat >"$temp/shim/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
[[ ${TAP_DEPLOY_KEY+x} != x ]] || { echo 'deploy key reached candidate checker' >&2; exit 1; }
exec "$REAL_GO" "$@"
GO
chmod +x "$temp/shim/go"
bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0 >"$temp/publish.log" 2>&1 || {
	cat "$temp/publish.log" >&2
	fail 'initial publication failed'
}
grep -Fq 'release-publish: PASS' "$temp/publish.log"
cmp "$temp/release-body" "$temp/candidate/release-notes.md"
"$REAL_GIT" --git-dir="$temp/tap-origin" show HEAD:Formula/sbxr.rb >"$temp/tap.rb"
cmp "$temp/tap.rb" "$temp/candidate/sbxr.rb"
head_before=$("$REAL_GIT" --git-dir="$temp/tap-origin" rev-parse HEAD)
: >"$temp/gh-calls"
mkdir "$temp/path with spaces"
(cd "$temp" && env GITHUB_RUN_ATTEMPT=2 TMPDIR="$temp/path with spaces" \
	bash "$repo/scripts/ci/release-publish.sh" "$temp/candidate" v0.2.0) >"$temp/retry.log" 2>&1
[[ $(grep -c '^release download$' "$temp/gh-calls") == 1 ]] || fail 'retry downloaded twice'
[[ $(grep -c '^api --paginate$' "$temp/gh-calls") == 1 ]] || fail 'retry listed twice'
[[ $("$REAL_GIT" --git-dir="$temp/tap-origin" rev-parse HEAD) == "$head_before" ]]
grep -Fq 'already current' "$temp/retry.log"
printf corrupt >>"$temp/assets/record.json"
reject 'release asset drift: record.json' bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0
cp "$temp/candidate/record.json" "$temp/assets/record.json"
rm "$temp/assets/record.json"
reject 'release asset digest mismatch: record.json' env FIXTURE_CORRUPT_UPLOAD=1 \
	bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0
cp "$temp/candidate/record.json" "$temp/assets/record.json"
"$REAL_GIT" -C "$temp/tap-seed" pull -q --ff-only
printf corrupt >>"$temp/tap-seed/Formula/sbxr.rb"
"$REAL_GIT" -C "$temp/tap-seed" add Formula/sbxr.rb
"$REAL_GIT" -C "$temp/tap-seed" -c user.name=Fixture -c user.email=fixture@example.com \
	-c commit.gpgsign=false commit -qm drift
"$REAL_GIT" -C "$temp/tap-seed" push -q origin HEAD
reject 'tap formula drift' bash scripts/ci/release-publish-tap.sh "$temp/candidate" "$temp/drift-stage"
sed -i.bak 's/version "0.2.0"/version "0.3.0"/' "$temp/tap-seed/Formula/sbxr.rb"
"$REAL_GIT" -C "$temp/tap-seed" add Formula/sbxr.rb
"$REAL_GIT" -C "$temp/tap-seed" -c user.name=Fixture -c user.email=fixture@example.com \
	-c commit.gpgsign=false commit -qm newer
"$REAL_GIT" -C "$temp/tap-seed" push -q origin HEAD
reject 'tap downgrade rejected' bash scripts/ci/release-publish-tap.sh "$temp/candidate" "$temp/downgrade-stage"
printf '[]\n' >"$temp/releases.json"
rm "$temp/assets/"*
reject 'tap downgrade rejected' bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0
jq -e '.[0][0].draft==true' "$temp/releases.json" >/dev/null || fail 'downgrade made release public'
sed -i.bak 's/version "0.3.0"/version "9223372036854775808.0.0"/' "$temp/tap-seed/Formula/sbxr.rb"
"$REAL_GIT" -C "$temp/tap-seed" add Formula/sbxr.rb
"$REAL_GIT" -C "$temp/tap-seed" -c user.name=Fixture -c user.email=fixture@example.com \
	-c commit.gpgsign=false commit -qm oversized
"$REAL_GIT" -C "$temp/tap-seed" push -q origin HEAD
reject 'tap version is invalid' bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0
# Restore the tap and retry the failed publication in a later workflow attempt.
cp "$temp/candidate/sbxr.rb" "$temp/tap-seed/Formula/sbxr.rb"
sed -i.bak 's/version "0.2.0"/version "0.1.0"/' "$temp/tap-seed/Formula/sbxr.rb"
"$REAL_GIT" -C "$temp/tap-seed" add Formula/sbxr.rb
"$REAL_GIT" -C "$temp/tap-seed" -c user.name=Fixture -c user.email=fixture@example.com \
	-c commit.gpgsign=false commit -qm restore
"$REAL_GIT" -C "$temp/tap-seed" push -q origin HEAD
head_before=$("$REAL_GIT" --git-dir="$temp/tap-origin" rev-parse HEAD)
reject 'fixture release edit failed' env FIXTURE_EDIT_FAIL=1 GITHUB_RUN_ATTEMPT=2 \
	bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0
[[ $("$REAL_GIT" --git-dir="$temp/tap-origin" rev-parse HEAD) == "$head_before" ]] ||
	fail 'failed release edit changed the tap head'
jq -e '.[0][0].draft==true' "$temp/releases.json" >/dev/null
env GITHUB_RUN_ATTEMPT=2 bash scripts/ci/release-publish.sh "$temp/candidate" v0.2.0 >"$temp/retry.log" 2>&1
jq -e '.[0][0].draft==false' "$temp/releases.json" >/dev/null
[[ $("$REAL_GIT" --git-dir="$temp/tap-origin" rev-parse HEAD) != "$head_before" ]]
"$REAL_GIT" --git-dir="$temp/tap-origin" show HEAD:Formula/sbxr.rb >"$temp/retried-formula"
cmp "$temp/retried-formula" "$temp/candidate/sbxr.rb"
unset TAP_DEPLOY_KEY

jq -n --arg sha "$GITHUB_SHA" '{id:42,path:".github/workflows/release.yml",event:"push",head_branch:"v0.2.0",
	head_sha:$sha,run_attempt:1,repository:{full_name:"albertsko/sbxr"}}' >"$temp/run.json"
jq -n '[{jobs:["tag","ci / lint","ci / test","ci / guest-tools-arm64","ci / Build (ubuntu-24.04)",
	"ci / Build (ubuntu-24.04-arm)","ci / Build (macos-latest)","deps / libkrun (darwin-arm64, macos-15)",
	"deps / libkrun (linux-amd64, ubuntu-24.04)","deps / libkrun (linux-arm64, ubuntu-24.04-arm)",
	"deps / kernel (amd64, ubuntu-24.04)","deps / kernel (arm64, ubuntu-24.04-arm)",
	"deps / guest-tools (amd64, ubuntu-24.04)","deps / guest-tools (arm64, ubuntu-24.04-arm)","image","assemble",
	"verify-linux (amd64)","verify-linux (arm64)","verify-darwin"] |
	map({name:.,run_attempt:1,status:"completed",conclusion:"success"})}]' >"$temp/jobs.json"
reject 'run ID must be numeric' bash scripts/ci/verify-release-local.sh invalid
cp "$temp/run.json" "$temp/good-run.json"
jq '.path=".github/workflows/ci.yml"' "$temp/good-run.json" >"$temp/run.json"
reject 'not a release workflow run' bash scripts/ci/verify-release-local.sh 42
cp "$temp/good-run.json" "$temp/run.json"
jq '.head_branch="v1000000000.2.0"' "$temp/good-run.json" >"$temp/run.json"
reject 'not a release workflow run' bash scripts/ci/verify-release-local.sh 42
jq '.head_branch="v0.2.0\n"' "$temp/good-run.json" >"$temp/run.json"
reject 'not a release workflow run' bash scripts/ci/verify-release-local.sh 42
cp "$temp/good-run.json" "$temp/run.json"
reject 'release tag must be annotated' env FIXTURE_TAG_TYPE=commit bash scripts/ci/verify-release-local.sh 42
cp "$temp/jobs.json" "$temp/good-jobs.json"
jq '.[0].jobs[0].status="in_progress" | .[0].jobs[0].conclusion=null' "$temp/jobs.json" >"$temp/jobs.tmp"
mv "$temp/jobs.tmp" "$temp/jobs.json"
reject 'incomplete prerequisite job' bash scripts/ci/verify-release-local.sh 42
jq '.[0].jobs |= map(select(.name != "assemble"))' "$temp/good-jobs.json" >"$temp/jobs.json"
reject 'incomplete prerequisite job' bash scripts/ci/verify-release-local.sh 42
cp "$temp/good-jobs.json" "$temp/jobs.json"
for substitution in ci deps; do
	old='ci / Build (ubuntu-24.04)'
	new='ci / Build (ubuntu-24x04)'
	if [[ $substitution == deps ]]; then
		old='deps / libkrun (linux-amd64, ubuntu-24.04)'
		new='deps / libkrun (linux-amd64, ubuntu-24.04-arm)'
	fi
	jq --arg old "$old" --arg new "$new" '.[0].jobs |= map(if .name==$old then .name=$new else . end)' \
		"$temp/good-jobs.json" >"$temp/jobs.json"
	reject 'incomplete prerequisite job' bash scripts/ci/verify-release-local.sh 42
done
cp "$temp/good-jobs.json" "$temp/jobs.json"
jq '.[0].jobs |= map(if .name=="verify-linux (arm64)" then .name="verify-linux (amd64)" else . end)' \
	"$temp/good-jobs.json" >"$temp/jobs.json"
reject 'incomplete prerequisite job' bash scripts/ci/verify-release-local.sh 42
cp "$temp/good-jobs.json" "$temp/jobs.json"
cat >"$temp/shim/sysctl" <<'SH'
#!/usr/bin/env bash
echo 0
SH
chmod +x "$temp/shim/sysctl"
(cd "$temp" && reject 'HVF unavailable' bash "$repo/scripts/ci/verify-release-local.sh" 42)
jq '.run_attempt=2' "$temp/good-run.json" >"$temp/run.json"
jq '.[0].jobs |= map(select(.name=="verify-linux (arm64)") | .run_attempt=2)' \
	"$temp/good-jobs.json" >"$temp/retry-jobs.json"
jq '.[0].jobs |= map(if .name=="verify-linux (arm64)" then .conclusion="failure" else . end)' \
	"$temp/good-jobs.json" >"$temp/jobs.json"
(cd "$temp" && reject 'HVF unavailable' bash "$repo/scripts/ci/verify-release-local.sh" 42)
echo 'PASS: local verifier follows candidate-1 after a partial attempt-2 retry'
jq '.[0].jobs[0].conclusion="failure"' "$temp/retry-jobs.json" >"$temp/retry-jobs.tmp"
mv "$temp/retry-jobs.tmp" "$temp/retry-jobs.json"
reject 'incomplete prerequisite job' bash scripts/ci/verify-release-local.sh 42
cp "$temp/good-run.json" "$temp/run.json"
cp "$temp/good-jobs.json" "$temp/jobs.json"
reject 'sbxr-keychain-helper: FAILED' env SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64="$(printf '%064d' 0)" \
	bash scripts/ci/release-verify-darwin.sh "$temp/candidate"
cat >"$temp/shim/codesign" <<'SH'
#!/usr/bin/env bash
echo 'fixture invalid Darwin signature' >&2
exit 1
SH
chmod +x "$temp/shim/codesign"
reject 'fixture invalid Darwin signature' bash scripts/ci/release-verify-darwin.sh "$temp/candidate"
echo 'release-scripts-test: PASS'
