#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/side-by-side.sh"
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
fail() { echo "side by side: $1" >&2; exit 1; }

meets_the_others() {
  : > "$fixture/arrived-$1"
  for _ in {1..100}; do
    (($(find "$fixture" -name 'arrived-*' | wc -l) < 3)) || { echo "met"; return 0; }
    sleep 0.05
  done
  return 1
}
side_by_side meets_the_others one two three > "$fixture/output" || fail 'the steps waited for each other'
[[ $(sort "$fixture/output") == $'one: met\nthree: met\ntwo: met' ]] || fail 'a line does not say whose it is'

breaks_halfway() {
  if [[ "$1" == broken ]]; then false; fi
  sleep 0.2
  : > "$fixture/finished-$1"
}
if bash -c "set -euo pipefail; source '$(dirname "${BASH_SOURCE[0]}")/side-by-side.sh'; fixture='$fixture'
$(declare -f breaks_halfway)
side_by_side breaks_halfway broken whole
: > '$fixture/continued'" 2> "$fixture/errors"; then fail 'a failed step passed'; fi
[[ ! -e "$fixture/finished-broken" ]] || fail 'a step went on after a command in it failed'
[[ -e "$fixture/finished-whole" ]] || fail 'a failed step cut off another'
[[ ! -e "$fixture/continued" ]] || fail 'the script went on after a failed step'
grep -qx 'breaks_halfway failed for: broken' "$fixture/errors" || fail 'the failed step is not named'

announces() { echo "::group::$1"; }
[[ $(side_by_side announces one) == '::group::one' ]] || fail 'a workflow command was changed'
echo 'side by side: ok'
