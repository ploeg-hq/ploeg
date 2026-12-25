#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
render() { helm template ploeg ops/helm/ploeg -f ops/helm/ploeg/ci/required-values.yaml "$@" 2>&1; }
fail() { echo "chart values: $1" >&2; exit 1; }

for misspelt in executr image.tga worker.imge worker.image.tga claudeRunner.imge claudeRunner.image.tga claudeRunner.environmentSecret.nme \
  database.uri database.existingSecret.nme service.prt webhook.secret webhook.existingSecret.nme tracker.clickup.team \
  executor.nmespace executor.cronjob.schedul executor.github.appid executor.gitlab.mintperrun executor.litellm.baseURL executor.litellm.masterKeySecret.nme \
  executor.scaler.hst executor.scaler.passwordSecret.nme; do
  if refusal=$(render --set "$misspelt=x"); then fail "$misspelt was ignored without a word"; fi
  grep -q "additional properties '${misspelt##*.}' not allowed" <<< "$refusal" || fail "the refusal of $misspelt does not name it: $refusal"
done

if refusal=$(render --set-string config.teams.agents.spendCap.usd=0.05 --set config.teams.agents.spendCap.period=day); then fail 'a spend cap given as text was accepted, and ploegd does not start with one'; fi
grep -q "/config/teams/agents/spendCap/usd': got string, want number" <<< "$refusal" || fail "the refusal of a spend cap given as text does not name it: $refusal"
render --set-json 'config={"teams":{"agents":{"spendCap":{"usd":0.05,"period":"day"}},"readers":{"spendCap":null},"plain":null}}' > /dev/null || fail "a valid roster was refused"

render --set global.region=eu --set enabled=true --set-json 'x-pool={"pool":"agents"}' > /dev/null || fail 'a parent chart or a YAML anchor was refused'
render --set env.PLOEG_ANYTHING=1 --set-json 'nodeSelector={"example.com/pool":"a"}' --set-json 'executor.workerResources={"requests":{"example.com/gpu":"1"}}' > /dev/null || fail 'a map with names of its own was refused'
echo 'chart values: ok'
