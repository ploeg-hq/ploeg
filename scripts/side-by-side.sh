#!/usr/bin/env bash
side_by_side() {
  local step=$1 item failed=()
  shift
  local -A running=()
  for item in "$@"; do
    { "$step" "$item" 2>&1 | sed -u "/^::/!s|^|$item: |"; } &
    running[$item]=$!
  done
  for item in "$@"; do
    wait "${running[$item]}" || failed+=("$item")
  done
  [[ "${#failed[@]}" == 0 ]] || { echo "$step failed for: ${failed[*]}" >&2; return 1; }
}
