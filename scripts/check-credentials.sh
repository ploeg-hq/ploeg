#!/usr/bin/env bash
set -euo pipefail
usage="usage: check-credentials.sh listed | due <YYYY-MM-DD>"
page=docs/ops/credentials.md
fields=("For" "Without it" "Issued by" "Who can replace it" "Ends" "Set it" "Check it")

end_dates() {
  awk '/^### `/ { name = $2; gsub(/`/, "", name) } /^- \*\*Ends:\*\* / { sub(/^- \*\*Ends:\*\* /, ""); print name "\t" $0 }' "$page"
}

listed() {
  local described read_by_workflows failed=0 name end field
  described=$(sed -n 's/^### `\([A-Za-z0-9_]*\)`.*/\1/p' "$page" | sort)
  read_by_workflows=$(grep -rhoE 'secrets\.[A-Za-z0-9_]+' .github | sed 's/^secrets\.//' | grep -vx GITHUB_TOKEN | sort -u || true)
  if [ "$described" != "$read_by_workflows" ]; then
    echo "check-credentials: $page and the workflows name different secrets (< page, > workflows)" >&2
    diff <(echo "$described") <(echo "$read_by_workflows") >&2 || true
    failed=1
  fi
  for name in $described; do
    for field in "${fields[@]}"; do
      if ! awk -v heading="### \`$name\`" -v line="- **$field:** " '/^##/ { inside = ($0 == heading) } inside && index($0, line) == 1 { found = 1 } END { exit !found }' "$page"; then
        echo "check-credentials: $name has no \"$field\" line in $page" >&2
        failed=1
      fi
    done
  done
  while IFS=$'\t' read -r name end; do
    if ! [[ "$end" =~ ^([0-9]{4}-[0-9]{2}-[0-9]{2}|unknown|never|not\ set)$ ]]; then
      echo "check-credentials: $name ends \"$end\", which is no date, unknown, never or not set" >&2
      failed=1
    fi
  done < <(end_dates)
  return "$failed"
}

due() {
  local name end
  while IFS=$'\t' read -r name end; do
    if [ "$end" = unknown ]; then
      echo "- \`$name\`: its end date is not on record"
    elif [[ "$end" =~ ^[0-9] ]] && ! [[ "$end" > "$1" ]]; then
      echo "- \`$name\`: ends on $end"
    fi
  done < <(end_dates)
}

case "${1:-}" in
  listed) [ $# -eq 1 ] || { echo "$usage" >&2; exit 2; }; listed ;;
  due) [ $# -eq 2 ] || { echo "$usage" >&2; exit 2; }; due "$2" ;;
  *) echo "$usage" >&2; exit 2 ;;
esac
