#!/usr/bin/env bash
set -euo pipefail
tag=${1:?usage: scripts/queue-checks.sh <release tag>}
: "${GITHUB_REPOSITORY:?}"

answer() {
  echo "$2"
  echo "passed=$1" >> "${GITHUB_OUTPUT:-/dev/null}"
}

if [[ "$tag" != *-rc.* ]]; then
  answer false "$tag is a stable release, so this run checks it."
  exit 0
fi
commit=$(git rev-parse --verify "refs/tags/$tag^{commit}")
runs=$(gh api "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/runs?head_sha=$commit&event=merge_group&status=success&per_page=1" --jq .total_count) || runs=unknown
if [[ ! "$runs" =~ ^[0-9]+$ ]]; then
  answer false "GitHub did not say whether the merge queue passed $commit, so this run checks it."
elif ((runs == 0)); then
  answer false "The merge queue did not pass $commit, so this run checks it."
else
  answer true "The merge queue passed $commit, so this run does not check it again."
fi
