#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
cat >"$temp/pass.yml" <<'YAML'
name: Fixture
on: pull_request
permissions:
  contents: read
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: jdx/mise-action@924e7c586e33d7d4bae9c14e26c5d22e2beb6e78 # v5.3.0
        with:
          cache_save: ${{ github.event_name == 'push' && github.ref == 'refs/heads/main' }}
      - run: echo ok
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        if: github.event_name == 'push' && github.ref == 'refs/heads/main'
        with:
          path: cache
          key: fixture
YAML

sed 's|jdx/mise-action@924e7c586e33d7d4bae9c14e26c5d22e2beb6e78|./.github/actions/fixture|' \
	"$temp/pass.yml" >"$temp/pass-local-action.yml"
sed "s/github.ref == 'refs\\/heads\\/main'/startsWith(github.ref, 'refs\\/tags\\/')/g" \
	"$temp/pass.yml" >"$temp/pass-tags.yml"
sed 's/cache_save: .*/cache_save: false/' "$temp/pass.yml" >"$temp/pass-disabled.yml"
sed 's|actions/cache/save@|actions/cache@|' "$temp/pass.yml" >"$temp/pass-combined.yml"
sed '/if: github.event_name/d' "$temp/pass-combined.yml" >"$temp/cache-save-combined.yml"
sed '/cache_save:/d' "$temp/pass.yml" >"$temp/mise-cache-policy.yml"
sed '/jdx\/mise-action@/,/run:/s/with:/env:/' "$temp/pass-disabled.yml" >"$temp/mise-cache-policy-env.yml"
sed 's/cache_save:/cache:/' "$temp/mise-cache-policy-env.yml" >"$temp/mise-cache-policy-env-cache.yml"
sed 's/          cache_save:/          nested:\
            cache_save:/' "$temp/pass-disabled.yml" >"$temp/mise-cache-policy-nested.yml"
sed '/cache_save:/a\
        env:\
          cache_save: true
' "$temp/pass-disabled.yml" >"$temp/pass-cache-env.yml"
sed 's/cache_save: .*/cache: false/' "$temp/pass.yml" >"$temp/pass-mise-no-cache.yml"
sed 's/run: echo ok/run: |/' "$temp/pass.yml" >"$temp/multiline-run.yml"
sed 's/on: pull_request/on: pull_request_target/' "$temp/pass.yml" >"$temp/unsafe-trigger.yml"
sed 's/@3d3c42e5aac5ba805825da76410c181273ba90b1/@v7/' "$temp/pass.yml" >"$temp/action-pin.yml"
sed 's/persist-credentials: false/persist-credentials: true/' "$temp/pass.yml" >"$temp/checkout-credentials.yml"
sed 's/run: echo ok/run: echo ${{ github.head_ref }}/' "$temp/pass.yml" >"$temp/untrusted-run.yml"
sed "/if: github.event_name/d" "$temp/pass.yml" >"$temp/cache-save.yml"
sed 's/cache_save: .*/cache_save: true/' "$temp/pass.yml" >"$temp/cache-save-input.yml"
sed 's/on: pull_request/on: workflow_run/' "$temp/pass.yml" >"$temp/unsafe-trigger-run.yml"
sed 's/github.head_ref/github.event.issue.title/' "$temp/untrusted-run.yml" >"$temp/untrusted-run-event.yml"
sed 's/run: |/run: >/' "$temp/multiline-run.yml" >"$temp/multiline-run-folded.yml"
sed '/run: echo ok/a\
          continued
' "$temp/pass.yml" >"$temp/multiline-run-plain.yml"
sed "s/if: github.event_name.*/if: github.ref == 'refs\\/heads\\/main'/" \
	"$temp/pass.yml" >"$temp/cache-save-no-push.yml"
sed "s/if: github.event_name.*/& || github.event_name == 'pull_request'/" \
	"$temp/pass.yml" >"$temp/cache-save-or.yml"
sed 's/if: github/if: ! github/' "$temp/pass.yml" >"$temp/cache-save-negated.yml"
sed "/if: github.event_name/d" "$temp/pass.yml" >"$temp/cache-save-next-step.yml"
cat >>"$temp/cache-save-next-step.yml" <<'YAML'
      - env: {LABEL: ok}
        if: github.event_name == 'push' && github.ref == 'refs/heads/main'
        run: echo ok
YAML
sed 's/run: echo ok/run: '\''echo "issue #${{ github.event.issue.title }}"'\''/' \
	"$temp/pass.yml" >"$temp/untrusted-run-quoted.yml"
sed 's/run: echo ok/name: Reject workflow_run\
        run: echo ok/' "$temp/pass.yml" >"$temp/pass-trigger-name.yml"
sed "s/github.event_name == 'push' \\&\\& github.ref == 'refs\\/heads\\/main'/\
github.ref == 'refs\\/heads\\/main' \\&\\& github.event_name == 'push'/g" \
	"$temp/pass.yml" >"$temp/pass-reversed.yml"
sed "s/github.ref == 'refs\\/heads\\/main'/startsWith(github.ref, 'refs\\/tags\\/')/g" \
	"$temp/pass-reversed.yml" >"$temp/pass-tags-reversed.yml"
for order in pass pass-reversed; do
	sed "/if: /s/$/ \\&\\& steps.image-cache.outputs.cache-hit != 'true'/" \
		"$temp/$order.yml" >"$temp/$order-cache-miss.yml"
	sed "/if: /s/$/ \\&\\& matrix.shard == 'helpers'/" \
		"$temp/$order-cache-miss.yml" >"$temp/$order-registry-writer.yml"
done
sed "s/ \\&\\& steps.image-cache/ || steps.image-cache/" \
	"$temp/pass-cache-miss.yml" >"$temp/cache-save-miss-or.yml"
sed "s/ \\&\\& matrix.shard/ || matrix.shard/" \
	"$temp/pass-registry-writer.yml" >"$temp/cache-save-writer-or.yml"
sed 's/on: pull_request/on: [pull_request, workflow_run]/' "$temp/pass.yml" >"$temp/unsafe-trigger-list.yml"
sed 's/on: pull_request/on: {pull_request_target: {}}/' "$temp/pass.yml" >"$temp/unsafe-trigger-map.yml"
sed 's/on: pull_request/on:\
  workflow_run:/' "$temp/pass.yml" >"$temp/unsafe-trigger-block.yml"

sed '/contents: read/a\
  packages: write
' "$temp/pass.yml" >"$temp/packages-write.yml"
sed 's/permissions:/permissions: {packages: write}/; /contents: read/d' \
	"$temp/pass.yml" >"$temp/packages-write-inline.yml"
sed 's/packages: write/packages: "write"/' "$temp/packages-write.yml" >"$temp/packages-write-double.yml"
sed "s/packages: write/packages: 'write'/" "$temp/packages-write-inline.yml" >"$temp/packages-write-single.yml"
sed 's/contents: read/contents: read # packages: write/' "$temp/pass.yml" >"$temp/pass-permission-comment.yml"
sed '/contents: read/a\
  # packages: write
' "$temp/pass.yml" >"$temp/pass-permission-comment-line.yml"
cp "$temp/packages-write.yml" "$temp/image.yml"
if bash scripts/ci/workflow-rules.sh "$temp/image.yml" >"$temp/output" 2>&1; then
	cat "$temp/output" >&2
	exit 1
fi
rm "$temp/image.yml"
sed 's/permissions:/permissions: {"packages":"write"}/; /contents: read/d' \
	"$temp/pass.yml" >"$temp/packages-write-json.yml"
cp "$temp/pass.yml" "$temp/packages-write-job.yml"
cat >>"$temp/packages-write-job.yml" <<'YAML'
  writer: {permissions: {packages: write}, runs-on: ubuntu-latest, steps: []}
YAML
sed 's/permissions:/permissions: write-all/; /contents: read/d' \
	"$temp/pass.yml" >"$temp/packages-write-all.yml"
cp "$temp/pass.yml" "$temp/packages-write-job-block.yml"
cat >>"$temp/packages-write-job-block.yml" <<'YAML'
  writer:
    permissions:
      "packages": "write"
    runs-on: ubuntu-latest
    steps: []
YAML
sed 's/run: echo ok/name: "packages: write"\
        run: echo ok/' \
	"$temp/pass.yml" >"$temp/pass-permission-text.yml"
sed 's/name: "packages: write"/name: permission-text/' \
	"$temp/pass-permission-text.yml" >"$temp/pass-permission-env.yml"
cat >>"$temp/pass-permission-env.yml" <<'YAML'
        env: {packages: write}
YAML

status=0
sed 's|actions/cache/save@|actions/cache/restore@|; s|path: cache|path: release-root|' \
	"$temp/pass.yml" >"$temp/release-root-cache.yml"
sed 's|path: cache|path: dist/libkrun|; s|key: fixture|key: library-shared|' \
	"$temp/pass.yml" >"$temp/producer-target-key.yml"
sed 's|path: release-root|path: \|\
            release-root|' "$temp/release-root-cache.yml" >"$temp/release-root-cache-block.yml"
for fixture in "$temp/"*.yml; do
	name=${fixture##*/}
	name=${name%.yml}
	result=0
	bash scripts/ci/workflow-rules.sh "$fixture" >"$temp/output" 2>&1 || result=$?
	expected=1
	[[ "$name" != pass* ]] || expected=0
	if [[ $result != "$expected" ]]; then
		printf 'workflow-rules-test: %s: expected %s, got %s\n' "$name" "$expected" "$result" >&2
		cat "$temp/output" >&2
		status=1
		continue
	fi
	[[ "$name" != pass* ]] || continue
	rule=$name
	case "$name" in
	packages-write-inline | packages-write-double | packages-write-single | packages-write-json | \
		packages-write-job | packages-write-job-block | packages-write-all) rule=packages-write ;;
	release-root-cache-block) rule=release-root-cache ;;
	mise-cache-policy-env | mise-cache-policy-env-cache | mise-cache-policy-nested) rule=mise-cache-policy ;;
	cache-save-input | cache-save-no-push | cache-save-or | cache-save-negated | cache-save-next-step | \
		cache-save-miss-or | cache-save-writer-or | cache-save-combined) rule=cache-save ;;
	unsafe-trigger-run | unsafe-trigger-list | unsafe-trigger-map | unsafe-trigger-block) rule=unsafe-trigger ;;
	untrusted-run-event | untrusted-run-quoted) rule=untrusted-run ;;
	multiline-run-folded | multiline-run-plain) rule=multiline-run ;;
	esac
	if ! grep -q ": workflow-rules: $rule\$" "$temp/output" ||
		[[ $(grep -c ': workflow-rules:' "$temp/output") != 1 ]]; then
		printf 'workflow-rules-test: %s: did not fail only its own rule\n' "$name" >&2
		cat "$temp/output" >&2
		status=1
	fi
done
printf 'workflow-rules-test: status=%s\n' "$status"
exit "$status"
