#!/usr/bin/env bash
set -euo pipefail
[[ $# -ge 1 ]] || { echo "usage: $0 <command> [argument]..." >&2; exit 2; }
resolver=$(mktemp)
echo 'nameserver 127.0.0.1' > "$resolver"
exec unshare --map-root-user --net --mount bash -euc '
  ip link set lo up
  mount --bind "$0" /etc/resolv.conf
  rm "$0"
  exec setpriv --bounding-set=-all,+net_bind_service "$@"' "$resolver" "$@"
