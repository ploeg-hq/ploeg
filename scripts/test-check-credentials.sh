#!/usr/bin/env bash
set -euo pipefail
check=$(cd "$(dirname "$0")" && pwd)/check-credentials.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
mkdir -p .github/workflows docs/ops

section() {
  printf '### `%s`\n\n- **For:** x\n- **Without it:** x\n- **Issued by:** x\n- **Who can replace it:** x\n- **Ends:** %s\n- **Set it:** x\n- **Check it:** x\n\n' "$1" "$2"
}

page() {
  { printf '# Credentials\n\n'; section A_TOKEN 2027-02-01; section B_TOKEN unknown; section C_ID never; section D_KEY 'not set'; } >docs/ops/credentials.md
}

workflow() {
  cat >.github/workflows/w.yml <<'YAML'
env:
  A: ${{ secrets.A_TOKEN }}
  B: ${{ secrets.B_TOKEN }}
  C: ${{ secrets.C_ID }}
  D: ${{ secrets.D_KEY }}
  T: ${{ secrets.GITHUB_TOKEN }}
YAML
}

refused() {
  local expected=$1 output
  if output=$(bash "$check" listed 2>&1); then
    echo "expected a refusal: $expected" >&2
    exit 1
  fi
  grep -qF "$expected" <<<"$output" || { echo "expected \"$expected\" in: $output" >&2; exit 1; }
}

page
workflow
bash "$check" listed

echo '  E: ${{ secrets.E_TOKEN }}' >>.github/workflows/w.yml
refused '> E_TOKEN'
workflow

section GONE never >>docs/ops/credentials.md
refused '< GONE'
page

sed -i.bak '/^### `B_TOKEN`/,/^### `C_ID`/{/Set it/d;}' docs/ops/credentials.md
refused 'B_TOKEN has no "Set it" line'
page

sed -i.bak 's/2027-02-01/soon/' docs/ops/credentials.md
refused 'A_TOKEN ends "soon"'
page

[ "$(bash "$check" due 2027-01-31)" = '- `B_TOKEN`: its end date is not on record' ]
[ "$(bash "$check" due 2027-02-01)" = "$(printf '%s\n%s' '- `A_TOKEN`: ends on 2027-02-01' '- `B_TOKEN`: its end date is not on record')" ]
sed -i.bak 's/unknown/never/' docs/ops/credentials.md
[ -z "$(bash "$check" due 2027-01-31)" ]

echo "check-credentials: every case behaves"
