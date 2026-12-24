#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
fail() { echo "cosign verify: $*" >&2; exit 1; }
mkdir "$fixture/bin"
cat > "$fixture/bin/cosign" <<'COSIGN'
#!/usr/bin/env bash
set -euo pipefail
[[ "$*" == "verify-attestation --type openvex registry.example/ploegd@sha256:abc" ]] || { echo "unexpected cosign $*" >&2; exit 2; }
echo look >> "$FAKE_LOOKS"
if (($(wc -l < "$FAKE_LOOKS") <= FAKE_REFUSALS)); then
  printf 'Error: %s\nerror during command execution: %s\n' "$FAKE_ERROR" "$FAKE_ERROR" >&2
  exit 1
fi
COSIGN
chmod +x "$fixture/bin/cosign"
verify() {
  : > "$fixture/looks"
  PATH="$fixture/bin:$PATH" FAKE_LOOKS="$fixture/looks" FAKE_REFUSALS=$1 FAKE_ERROR=$2 COSIGN_VERIFY_ATTEMPTS=3 COSIGN_VERIFY_WAIT_SECONDS=0 \
    bash "$root/scripts/cosign-verify.sh" verify-attestation --type openvex registry.example/ploegd@sha256:abc > /dev/null 2>&1
}
looks() { wc -l < "$fixture/looks"; }
verify 0 '' || fail 'a signature the registry shows was refused'
[[ $(looks) == 1 ]] || fail 'looked again after a signature that verified'
for lag in 'no signatures found' 'no matching attestations: ' 'none of the attestations matched the predicate type: https://example.com/verdict, found: https://openvex.dev/ns'; do
  verify 2 "$lag" || fail "a signature the registry shows late stopped the release: $lag"
  [[ $(looks) == 3 ]] || fail "expected 3 looks, saw $(looks): $lag"
  if verify 99 "$lag"; then fail "a signature that never appears was reported verified: $lag"; fi
  [[ $(looks) == 3 ]] || fail "looking was not bounded: $(looks) looks: $lag"
done
for refusal in 'no matching signatures: invalid signature when validating ASN.1 encoded signature' \
  'no matching attestations: accepted signatures do not match threshold, Found: 0, Expected 1' \
  'no matching signatures: none of the expected identities matched what was in the certificate'; do
  if verify 1 "$refusal"; then fail "looked past: $refusal"; fi
  [[ $(looks) == 1 ]] || fail "looked again after: $refusal"
done
release="$root/scripts/release.sh"
if grep -Eq '^ *cosign verify' "$release"; then fail 'release.sh verifies without waiting for the registry'; fi
line() {
  local found
  found=$(grep -nE "$1" "$release" | cut -d: -f1)
  [[ "$found" =~ ^[0-9]+$ ]] || fail "expected one line of release.sh to match $1"
  echo "$found"
}
images_signed=$(line '^for name in "\$\{names\[@\]\}"; do sign_and_verify ')
images_attested=$(line '^attestation_assets=\(\)$')
chart_pushed=$(line '^bash scripts/push-chart\.sh ')
chart_signed=$(line '^sign_and_verify "\$chart_artifact"$')
((images_signed < images_attested && images_attested < chart_pushed && chart_pushed < chart_signed)) \
  || fail 'release.sh publishes the chart before every image it pins is signed and attested'
last_attested=$(grep -nE '^ *cosign attest ' "$release" | cut -d: -f1 | sort -n | tail -n 1)
((last_attested < chart_pushed)) || fail 'release.sh attests an image after it published the chart'
echo 'cosign verify: ok'
