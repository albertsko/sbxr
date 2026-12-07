#!/usr/bin/env bash
# shellcheck disable=SC2016
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
workflow=$PWD/.github/workflows/release.yml
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
fail() {
	echo "FAIL: $*" >&2
	exit 1
}
mkdir -p "$temp/scripts/ci"
cat >"$temp/scripts/ci/release-assemble.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
mkdir "$2"
printf '%s\n' "$GITHUB_RUN_ATTEMPT" >"$2/attempt"
SH
chmod +x "$temp/scripts/ci/release-assemble.sh"
command=$(yq -r '.jobs.assemble.steps[] | select(.id=="assemble") | .run' "$workflow")
[[ -n $command ]] || fail 'assembly step does not expose its producing attempt'
cd "$temp"
export GITHUB_RUN_ATTEMPT=1 GITHUB_OUTPUT=$temp/output IMAGE_DIGEST=fixture
bash -euo pipefail -c "$command"
[[ $(cat candidate/attempt) == 1 ]]
producing_attempt=$(sed -n 's/^attempt=//p' "$GITHUB_OUTPUT")
[[ $producing_attempt == 1 ]] || fail 'assembly output lost producing attempt'
output=$(yq -r '.jobs.assemble.outputs.attempt' "$workflow")
output=${output//'${{ steps.assemble.outputs.attempt }}'/$producing_attempt}
[[ $output == 1 ]] || fail 'assembly job does not forward the producing attempt'
export GITHUB_RUN_ATTEMPT=2
for job in verify-linux verify-darwin publish; do
	name=$(JOB=$job yq -r '.jobs[strenv(JOB)].steps[] | select(.uses | test("actions/download-artifact@")) | .with.name' \
		"$workflow")
	name=${name//'${{ needs.assemble.outputs.attempt }}'/$producing_attempt}
	name=${name//'${{ github.run_attempt }}'/$GITHUB_RUN_ATTEMPT}
	[[ $name == candidate-1 ]] || fail "$job lost the original candidate on retry"
done
attempt=$(yq -r '.jobs.publish.steps[] | select(.env.SBXR_RELEASE_ATTEMPT) | .env.SBXR_RELEASE_ATTEMPT' "$workflow")
attempt=${attempt//'${{ needs.assemble.outputs.attempt }}'/$producing_attempt}
[[ $attempt == 1 ]] || fail 'publication validates the rerun attempt instead of the assembly attempt'
echo 'release-workflow-test: PASS'
