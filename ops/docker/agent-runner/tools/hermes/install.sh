#!/usr/bin/env bash
# Installs Hermes Agent and Ploeg's launcher for it under the given directory.
# PyPI stopped at 0.19.0 and upstream refuses to build a wheel, so this checks
# out the release's commit and installs it in place, from upstream's uv.lock.
set -euo pipefail

# renovate: datasource=github-tags depName=NousResearch/hermes-agent
HERMES_VERSION=v1.0.6
HERMES_COMMIT=bfc3c81caa2837c53baa6930c3c9a458b1c0acc0

[[ $# -eq 1 ]] || { echo "usage: $0 <directory>" >&2; exit 2; }
here="$(cd "$(dirname "$0")" && pwd)"
mkdir -p "$1"
target="$(cd "$1" && pwd)"
src="$target/src"

git init -q "$src"
git -C "$src" sparse-checkout set --no-cone '/*' '!/apps/' '!/tests/' '!/contributors/' '!/evals/' '!/docker/' '!/nix/' '!/optional-skills/' '!/ui-tui/' '!/scripts/whatsapp-bridge/' '!/plugins/platforms/photon/sidecar/'
git -C "$src" fetch -q --depth 1 --filter=blob:none https://github.com/NousResearch/hermes-agent "refs/tags/$HERMES_VERSION"
[[ "$(git -C "$src" rev-parse 'FETCH_HEAD^{commit}')" == "$HERMES_COMMIT" ]] || {
  echo "Hermes' tag $HERMES_VERSION is not commit $HERMES_COMMIT" >&2
  exit 1
}
git -C "$src" -c advice.detachedHead=false checkout -q FETCH_HEAD

# The tag calls itself 0.0.0, which vulnerability scanners read as older than
# every fix.
sed -i "s/^version = \"0\.0\.0\"$/version = \"${HERMES_VERSION#v}\"/" "$src/pyproject.toml"
grep -qx "version = \"${HERMES_VERSION#v}\"" "$src/pyproject.toml" || {
  echo "could not write version ${HERMES_VERSION#v} into Hermes' pyproject.toml" >&2
  exit 1
}

UV_PROJECT_ENVIRONMENT="$target/.venv" uv sync --project "$src" --frozen --extra acp --no-default-groups --compile-bytecode --python 3.14

cp "$here/ploeg_hermes_acp.py" "$target/"
mkdir -p "$target/bin"
printf '#!/bin/sh\nexec "%s/.venv/bin/python" "%s/ploeg_hermes_acp.py" "$@"\n' "$target" "$target" > "$target/bin/ploeg-hermes-acp"
chmod 755 "$target/bin/ploeg-hermes-acp"
echo "$HERMES_VERSION" > "$target/version"
rm -rf "$src/.git"
rm -f "$src/uv.lock" "$src"/pnpm-* "$src/package.json"
