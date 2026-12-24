#!/usr/bin/env bash
set -euo pipefail
title=${1:?expected the title of the one issue to keep}
introduction=${2:?expected the text above the list}
resolved=${3:?expected the comment that closes the issue}
: "${REPO:?}"
list=$(cat)
existing=$(gh issue list --repo "$REPO" --state open --search "in:title \"$title\"" --json number,title --jq "map(select(.title == \"$title\")) | .[0].number // empty")
if [ -z "$list" ]; then
  [ -z "$existing" ] || gh issue close "$existing" --repo "$REPO" --comment "$resolved"
  exit 0
fi
body=$(printf '%s\n\n%s' "$introduction" "$list")
if [ -n "$existing" ]; then
  gh issue edit "$existing" --repo "$REPO" --body "$body"
else
  gh issue create --repo "$REPO" --title "$title" --body "$body"
fi
