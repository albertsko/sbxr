#!/usr/bin/env bash
set -euo pipefail
report=$1
[[ -s $report ]] || exit 0
repo=albertsko/sbxr
marker=$(head -n 1 "$report")
[[ $marker =~ ^'<!-- sbxr-guest-security:sha256:'[a-f0-9]{64}' -->'$ ]]
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
gh api --paginate --slurp "repos/$repo/issues?state=open&per_page=100" >"$work/issues"
jq --arg marker "$marker" '[.[][] | select(.pull_request == null) |
	select((.body // "") | startswith($marker + "\n"))]' "$work/issues" >"$work/matching"
[[ $(jq length "$work/matching") -le 1 ]]
number=$(jq -r '.[0].number // empty' "$work/matching")
jq -n --rawfile body "$report" '{title:"Guest package updates need a patch release",body:$body}' >"$work/body"
if [[ -z $number ]]; then
	gh api --method POST "repos/$repo/issues" --input "$work/body" >/dev/null
	exit 0
fi
jq -jr '.[0].body' "$work/matching" >"$work/old"
cmp -s "$work/old" "$report" && exit 0
gh api --method PATCH "repos/$repo/issues/$number" --input "$work/body" >/dev/null
