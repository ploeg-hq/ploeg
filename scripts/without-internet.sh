#!/usr/bin/env bash
set -euo pipefail
[[ $# -ge 1 ]] || { echo "usage: $0 <command> [argument]..." >&2; exit 2; }
own_name=without-internet
network_files=$(mktemp -d)
echo 'nameserver 127.0.0.1' > "$network_files/resolv.conf"
echo "127.0.0.1 localhost $own_name" > "$network_files/hosts"
exec unshare --map-root-user --net --mount --uts bash -euc '
  hostname "$1"
  ip link set lo up
  mount --bind "$0/resolv.conf" /etc/resolv.conf
  mount --bind "$0/hosts" /etc/hosts
  rm -r "$0"
  echo 0 > /proc/sys/net/ipv4/ip_unprivileged_port_start
  shift
  exec unshare --map-user=1000 --map-group=1000 "$@"' "$network_files" "$own_name" "$@"
