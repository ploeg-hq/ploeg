#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: $0 <directory> <claude-code|codex|goose|hermes|opencode|openhands|openhands-agent-server|pi|qwen-code>..." >&2
  exit 2
}
[[ $# -ge 2 ]] || usage

ops="$(cd "$(dirname "$0")/.." && pwd)/ops"
image="$ops/docker/agent-runner"
mkdir -p "$1/bin"
target=$(cd "$1" && pwd)
shift

pinned() {
  local value
  value=$(sed -n "s/^ARG $1=//p" "$image/Dockerfile" | head -1)
  [[ -n "$value" ]] || { echo "the agent image's Dockerfile pins no $1" >&2; return 1; }
  printf '%s' "$value"
}

install_npm_tool() {
  mkdir -p "$target/$1"
  cp "$image/tools/$1/package.json" "$image/tools/$1/package-lock.json" "$target/$1/"
  npm ci --prefix "$target/$1" --omit=dev --ignore-scripts --no-audit --no-fund
}

install_claude_code() {
  local binary
  binary=$(PLOEG_CLAUDE_CODE_PIN="$ops/claude-runner/claude-code.env" PLOEG_CLAUDE_CODE_DIR="$target/claude-code" "$ops/claude-runner/install-claude-code")
  ln -sf "$binary" "$target/bin/claude"
  "$target/bin/claude" --version
}

install_goose() {
  local version sha256
  version=$(pinned GOOSE_VERSION)
  sha256=$(pinned GOOSE_SHA256_AMD64)
  curl -fsSL --retry 3 -o "$target/goose.tar.gz" "https://github.com/aaif-goose/goose/releases/download/v$version/goose-x86_64-unknown-linux-musl.tar.gz"
  echo "$sha256  $target/goose.tar.gz" | sha256sum -c -
  tar -xzf "$target/goose.tar.gz" -C "$target/bin" ./goose
  "$target/bin/goose" --version | grep -F "$version"
}

install_opencode() {
  install_npm_tool opencode
  (cd "$target/opencode/node_modules/@opencode/cli" && node postinstall.mjs)
  ln -sf "$target/opencode/node_modules/.bin/opencode" "$target/bin/opencode"
  "$target/bin/opencode" --version
}

install_qwen_code() {
  install_npm_tool qwen-code
  rm -rf "$target/qwen-code/node_modules/@lydell" "$target/qwen-code/node_modules/@qwen-code/qwen-code/node_modules/@lydell"
  ln -sf "$target/qwen-code/node_modules/.bin/qwen" "$target/bin/qwen"
  "$target/bin/qwen" --version
}

install_pi() {
  install_npm_tool pi
  ln -sf "$target/pi/node_modules/.bin/pi" "$target/pi/node_modules/.bin/pi-acp" "$target/bin/"
  PI_OFFLINE=1 "$target/bin/pi" --version
}

install_codex() {
  install_npm_tool codex
  ln -sf "$target/codex/node_modules/.bin/codex-acp" "$target/bin/codex-acp"
  "$target/bin/codex-acp" --version
}

install_openhands() {
  local version agent_store
  version=$(pinned OPENHANDS_VERSION)
  UV_TOOL_DIR="$target/uv" UV_TOOL_BIN_DIR="$target/bin" uv tool install --force --python 3.12 "openhands==$version" \
    --constraints "$image/openhands-$version.constraints.txt" --overrides "$image/openhands-overrides.txt"
  agent_store=$(find "$target/uv/openhands" -name agent_store.py -path '*/openhands_cli/*')
  grep -q 'load_public_skills=True' "$agent_store"
  sed -i 's/load_public_skills=True/load_public_skills=False/' "$agent_store"
  "$image/openhands-terminal-description.sh" "$target/uv/openhands"
}

install_openhands_agent_server() {
  mkdir -p "$target/openhands-agent-server"
  cp "$image/tools/openhands-agent-server/"{pyproject.toml,uv.lock} "$target/openhands-agent-server/"
  uv sync --project "$target/openhands-agent-server" --frozen --no-dev --python 3.12
  "$image/openhands-terminal-description.sh" "$target/openhands-agent-server/.venv"
  ln -sf "$target/openhands-agent-server/.venv/bin/agent-server" "$target/bin/agent-server"
}

install_hermes() {
  "$image/tools/hermes/install.sh" "$target/hermes"
  ln -sf "$target/hermes/bin/ploeg-hermes-acp" "$target/bin/ploeg-hermes-acp"
}

for agent in "$@"; do
  case "$agent" in
    claude-code) install_claude_code ;;
    codex) install_codex ;;
    goose) install_goose ;;
    hermes) install_hermes ;;
    opencode) install_opencode ;;
    openhands) install_openhands ;;
    openhands-agent-server) install_openhands_agent_server ;;
    pi) install_pi ;;
    qwen-code) install_qwen_code ;;
    *) usage ;;
  esac
done
