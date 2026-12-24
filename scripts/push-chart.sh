#!/usr/bin/env bash
set -euo pipefail
chart=${1:?expected a packaged chart}
repository=${2:?expected an oci:// chart repository}
output=${3:?expected a file for the output of the push that succeeded}
attempts=${CHART_PUSH_ATTEMPTS:-10}
wait_seconds=${CHART_PUSH_WAIT_SECONDS:-15}
registry_does_not_show_the_pushed_manifest_yet='failed to perform "Tag" on destination: sha256:[a-f0-9]{64}: not found'
for ((attempt = 1; ; attempt++)); do
  if helm push "$chart" "$repository" > "$output" 2>&1; then
    cat "$output"
    exit 0
  fi
  cat "$output" >&2
  grep -Eq "$registry_does_not_show_the_pushed_manifest_yet" "$output" || exit 1
  if ((attempt >= attempts)); then
    echo "$repository still does not show the manifest of $chart after $attempts pushes" >&2
    exit 1
  fi
  echo "Push $attempt: $repository does not show the manifest it accepted yet, pushing again in ${wait_seconds}s" >&2
  sleep "$wait_seconds"
done
