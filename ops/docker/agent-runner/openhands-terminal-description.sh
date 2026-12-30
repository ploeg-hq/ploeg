#!/usr/bin/env bash
set -euo pipefail

environment=${1:?usage: openhands-terminal-description.sh <Python environment that holds openhands-sdk>}

agent=$(find "$environment" -name agent.py -path '*/openhands/sdk/agent/agent.py')
[[ -n "$agent" && $(wc -l <<<"$agent") == 1 ]] || {
  echo "expected one openhands/sdk/agent/agent.py under $environment, found: ${agent:-none}" >&2
  exit 1
}

line='            summary = self._extract_summary(tool.name, arguments, tool=tool)'
[[ $(grep -cFx "$line" "$agent") == 1 ]] || {
  echo "$agent no longer reads a call's summary where a terminal description could become one" >&2
  exit 1
}

sed -i "s/^$line\$/            if tool.name == \"terminal\" and \"description\" in arguments:\n                arguments.setdefault(\"summary\", arguments.pop(\"description\"))\n&/" "$agent"
grep -A1 -Fx '                arguments.setdefault("summary", arguments.pop("description"))' "$agent" | grep -qFx "$line"
"$environment/bin/python" -m compileall -q "$agent"
