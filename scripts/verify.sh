#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
bash scripts/check-provenance.sh
test -z "$(gofmt -l .)"
go vet ./...
go build ./...
go test -count=1 ./...
bash scripts/brand-marks.sh
bash scripts/license-check.sh
bash scripts/test-release-policy.sh
bash scripts/test-queue-checks.sh
uv run --no-project python scripts/check-release-tooling.py
npm ci --prefix scripts/release-config --ignore-scripts --no-audit --no-fund
node --test scripts/release-config/test/*.test.cjs
bash scripts/test-package-chart.sh
bash scripts/test-push-chart.sh
bash scripts/test-cosign-verify.sh
bash scripts/test-side-by-side.sh
bash scripts/test-release-publish.sh
bash scripts/test-contract-bundle.sh
bash scripts/test-go-module-published.sh
bash scripts/test-release-consumers.sh
bash scripts/test-dco-check.sh
bash scripts/test-check-migration-order.sh
bash scripts/test-check-credentials.sh
bash scripts/test-keep-issue.sh
bash scripts/check-credentials.sh listed
bash scripts/test-claude-code-install.sh
bash scripts/test-check-go-toolchain.sh
bash scripts/test-quickstart.sh
bash scripts/test-support-matrix.sh
openspec validate --all --strict
required=ops/helm/ploeg/ci/required-values.yaml
uv run --no-project --with pyyaml==6.0.3 --with cel-python==0.4.0 python scripts/check-security-profile.py
helm lint ops/helm/ploeg -f "$required"
for variant in executor executor-cronjob executor-credential-gateway executor-credential-gateway-claude-environment executor-own-computer executor-gitlab executor-github executor-two-forges executor-runtime-forge monitoring grafana-dashboards grafana-operator knowledge-graph notes live-messages mcp claude-runner name-overrides; do
  values="ops/helm/ploeg/ci/${variant}-values.yaml"
  helm lint ops/helm/ploeg -f "$required" -f "$values"
  helm template ploeg ops/helm/ploeg -f "$required" -f "$values" >/dev/null
done
helm template ploeg ops/helm/ploeg -f "$required" >/dev/null
sh scripts/helm-golden.sh check
bash scripts/test-chart-refuses-unknown-values.sh
bash scripts/test-check-credential-gateway.sh
bash scripts/test-claude-runner-orchestrator.sh
bash scripts/test-chart-network-policies.sh
bash scripts/test-worker-boundary-probe.sh
bash scripts/test-alert-rules.sh
bash scripts/test-chart-dashboards.sh
