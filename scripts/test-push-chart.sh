#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
fail() { echo "push chart: $*" >&2; exit 1; }
digest="sha256:$(printf chart | sha256sum | cut -d' ' -f1)"
lag="Error: failed to perform \"Tag\" on destination: $digest: not found"
mkdir "$fixture/bin"
cat > "$fixture/bin/helm" <<'HELM'
#!/usr/bin/env bash
set -euo pipefail
[[ "$*" == "push $FAKE_CHART oci://registry.example/charts" ]] || { echo "unexpected helm $*" >&2; exit 2; }
echo push >> "$FAKE_PUSHES"
if (($(wc -l < "$FAKE_PUSHES") <= FAKE_REFUSALS)); then echo "$FAKE_ERROR" >&2; exit 1; fi
printf 'Pushed: registry.example/charts/ploeg:9.9.9\nDigest: %s\n' "$FAKE_DIGEST"
HELM
chmod +x "$fixture/bin/helm"
push() {
  : > "$fixture/pushes"
  PATH="$fixture/bin:$PATH" FAKE_CHART="$fixture/ploeg-9.9.9.tgz" FAKE_PUSHES="$fixture/pushes" FAKE_DIGEST=$digest \
    FAKE_REFUSALS=$1 FAKE_ERROR=$2 CHART_PUSH_ATTEMPTS=3 CHART_PUSH_WAIT_SECONDS=0 \
    bash "$root/scripts/push-chart.sh" "$fixture/ploeg-9.9.9.tgz" oci://registry.example/charts "$fixture/output" > /dev/null 2>&1
}
pushes() { wc -l < "$fixture/pushes"; }
push 0 "$lag" || fail 'a push the registry accepted was reported failed'
[[ $(pushes) == 1 ]] || fail 'pushed again after a push that succeeded'
push 2 "$lag" || fail 'a manifest the registry shows late stopped the release'
[[ $(pushes) == 3 ]] || fail "expected 3 pushes, saw $(pushes)"
[[ "$(sed -n 's/^Digest: *//p' "$fixture/output")" == "$digest" ]] || fail 'the output does not hold exactly the digest that was pushed'
if push 99 "$lag"; then fail 'a manifest that never appears was reported pushed'; fi
[[ $(pushes) == 3 ]] || fail "retrying was not bounded: $(pushes) pushes"
for refusal in 'Error: denied: permission_denied: write_package' 'Error: ghcr.io/ploeg-hq/charts/ploeg: not found'; do
  if push 1 "$refusal"; then fail "retried over: $refusal"; fi
  [[ $(pushes) == 1 ]] || fail "pushed again after: $refusal"
done
grep -q '^bash scripts/push-chart.sh "dist/ploeg-$version.tgz" oci://ghcr.io/ploeg-hq/charts dist/chart-push.txt$' "$root/scripts/release.sh" || fail 'release.sh does not push the chart through scripts/push-chart.sh'
if grep -q 'helm push' "$root/scripts/release.sh"; then fail 'release.sh pushes the chart without waiting for the registry'; fi
echo 'push chart: ok'
