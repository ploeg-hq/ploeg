#!/usr/bin/env bash
set -euo pipefail
(($# > 1)) || { echo "usage: $0 verify|verify-attestation <cosign arguments>" >&2; exit 2; }
attempts=${COSIGN_VERIFY_ATTEMPTS:-10}
wait_seconds=${COSIGN_VERIFY_WAIT_SECONDS:-15}
registry_does_not_show_what_was_signed_yet='^Error: (no signatures found|no matching attestations: *|none of the attestations matched the predicate type: .*)$'
errors=$(mktemp)
trap 'rm -f "$errors"' EXIT
for ((attempt = 1; ; attempt++)); do
  if cosign "$@" > /dev/null 2> "$errors"; then
    exit 0
  fi
  cat "$errors" >&2
  grep -Eq "$registry_does_not_show_what_was_signed_yet" "$errors" || exit 1
  if ((attempt >= attempts)); then
    echo "The registry still does not show what was signed for ${!#} after $attempts looks" >&2
    exit 1
  fi
  echo "Look $attempt: the registry does not show what was signed for ${!#} yet, looking again in ${wait_seconds}s" >&2
  sleep "$wait_seconds"
done
