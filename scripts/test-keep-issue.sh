#!/usr/bin/env bash
set -euo pipefail
keep=$(cd "$(dirname "$0")" && pwd)/keep-issue.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1 $2" = "issue list" ]; then printf '%s' "$FAKE_EXISTING"; exit "${FAKE_LIST_EXIT:-0}"; fi
printf '%s\n' "$@" > "$FAKE_CALL"
GH
chmod +x "$work/bin/gh"
expect() {
  local existing=$1 list=$2 want=$3
  rm -f "$work/call"
  printf '%s' "$list" | PATH="$work/bin:$PATH" REPO=o/r FAKE_CALL="$work/call" FAKE_EXISTING=$existing bash "$keep" 'A title' 'Read this.' 'All done.'
  local got=
  [ ! -e "$work/call" ] || got=$(cat "$work/call")
  [ "$got" = "$want" ] || { printf 'keep-issue: want\n%s\ngot\n%s\n' "$want" "$got" >&2; exit 1; }
}
expect '' '' ''
expect '' '- one' $'issue\ncreate\n--repo\no/r\n--title\nA title\n--body\nRead this.\n\n- one'
expect 7 $'- one\n- two' $'issue\nedit\n7\n--repo\no/r\n--body\nRead this.\n\n- one\n- two'
expect 7 '' $'issue\nclose\n7\n--repo\no/r\n--comment\nAll done.'
if printf -- '- one' | PATH="$work/bin:$PATH" REPO=o/r FAKE_CALL="$work/call" FAKE_EXISTING='' FAKE_LIST_EXIT=1 bash "$keep" 'A title' 'Read this.' 'All done.' 2>/dev/null; then
  echo 'keep-issue: opened an issue although it could not look for the open one' >&2
  exit 1
fi
echo 'keep-issue: every case behaves'
