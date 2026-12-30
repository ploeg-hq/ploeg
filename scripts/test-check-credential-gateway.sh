#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
chart="$root/ops/helm/ploeg"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
keys=silver--builder,silver--reviewer,zinc--default,tin--default,copper--default
helm template ploeg "$chart" -f "$chart/ci/required-values.yaml" -f "$chart/ci/executor-credential-gateway-values.yaml" >"$work/render.yaml"

own_computer_keys=silver--builder,silver--reviewer,zinc--default
helm template ploeg "$chart" -f "$chart/ci/required-values.yaml" -f "$chart/ci/executor-own-computer-values.yaml" >"$work/own-computer.yaml"

check() {
  uv run -q --no-project --with pyyaml==6.0.3 python "$root/scripts/check-credential-gateway.py" "$1" ploeg-workers "${2:-$keys}"
}

mutate_own_computer() {
  uv run -q --no-project --with pyyaml==6.0.3 python - "$work/own-computer.yaml" "$2" >"$1" <<'PY'
import json
import sys
import yaml

documents = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
offered = next(d for d in documents if d.get('kind') == 'ConfigMap' and d['metadata']['name'].endswith('-own-computer'))
pods = json.loads(offered['data']['pods.json'])
pod = pods[0]['pod']['spec']
gateway = next(d for d in documents if d.get('kind') == 'NetworkPolicy' and d['metadata']['name'].endswith('-credential-gateway'))
listener = next(r for r in gateway['spec']['ingress'] if any(p['port'] == 8085 for p in r['ports']))
exec(sys.argv[2])
offered['data']['pods.json'] = json.dumps(pods)
yaml.safe_dump_all(documents, sys.stdout)
PY
}

mutate() {
  uv run -q --no-project --with pyyaml==6.0.3 python - "$work/render.yaml" "$2" >"$1" <<'PY'
import sys
import yaml

documents = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
job = next(d for d in documents if d.get('kind') == 'ScaledJob' and d['metadata']['name'] == 'ploeg-worker-silver-builder')
pod = job['spec']['jobTargetRef']['template']['spec']
worker = next(c for c in pod['containers'] if c['name'] == 'worker')
policy = next(d for d in documents if d.get('kind') == 'NetworkPolicy' and d['metadata']['name'].endswith('-worker'))
adapter = next(d for d in documents if d.get('kind') == 'Deployment' and d['metadata']['name'].endswith('-mcp-grafana'))['spec']['template']
exec(sys.argv[2])
yaml.safe_dump_all(documents, sys.stdout)
PY
}

check "$work/render.yaml" >/dev/null || { echo 'the credential gateway check refuses the gateway render it must pass' >&2; exit 1; }
helm template ploeg "$chart" -f "$chart/ci/required-values.yaml" -f "$chart/ci/executor-credential-gateway-values.yaml" \
  --set-json 'executor.harness.telemetry={"endpoint":"http://otel-collector.observability.svc:4318","allowHarnesses":["openhands"]}' \
  --set-json 'networkPolicy.worker.extraEgress=[{"to":[{"ipBlock":{"cidr":"203.0.113.9/32"}}],"ports":[{"protocol":"TCP","port":443}]}]' >"$work/extra.yaml"
if ! out=$(check "$work/extra.yaml"); then
  echo 'a telemetry endpoint or networkPolicy.worker.extraEgress widens the egress of a gateway-mode Run pod:' >&2
  echo "$out" >&2
  exit 1
fi

cases=(
  "worker.setdefault('securityContext', {})['privileged'] = True|container worker is privileged"
  "pod['hostNetwork'] = True|the pod sets hostNetwork"
  "worker['env'].append({'name': 'DOCKER_HOST', 'value': 'tcp://localhost:2376'})|container worker renders DOCKER_HOST"
  "worker['env'].append({'name': 'DOCKER_CERT_PATH', 'value': '/certs/client'})|container worker renders DOCKER_CERT_PATH"
  "pod['volumes'].append({'name': 'docker-certs', 'emptyDir': {}}); worker['volumeMounts'].append({'name': 'docker-certs', 'mountPath': '/certs'})|a Docker daemon's client certificates"
  "pod['volumes'].append({'name': 'injected', 'hostPath': {'path': '/var/lib/kubelet'}})|volume injected is of type hostPath"
  "pod['volumes'].append({'name': 'injected', 'csi': {'driver': 'secrets-store.csi.k8s.io'}})|volume injected is of type csi"
  "pod['volumes'].append({'name': 'injected', 'persistentVolumeClaim': {'claimName': 'login'}})|volume injected is of type persistentVolumeClaim"
  "next(d for d in documents if d.get('kind') == 'SandboxTemplate')['spec']['networkPolicyManagement'] = 'Managed'|adds a managed NetworkPolicy"
  "del adapter['metadata']['labels']['ploeg.webgrip.dev/team']|names no Team"
  "adapter['spec']['containers'][0]['volumeMounts'].append({'name': 'sessions', 'mountPath': '/tmp'})|mounts a /tmp its sessions share"
  "adapter['spec']['containers'][0]['command'].remove('--sessions-dir=/sessions')|gives its sessions no directories of their own"
  "policy['spec']['egress'].append({'to': [{'ipBlock': {'cidr': '0.0.0.0/0'}}], 'ports': [{'protocol': 'TCP', 'port': 4318}]})|lets Run pods reach more than DNS and the gateway"
)
own_computer_cases=(
  "pod['containers'][0]['env'].append({'name': 'EXTRA', 'value': '1'})|is not the one the cluster runs"
  "pod['volumes'].append({'name': 'home', 'hostPath': {'path': '/Users'}})|is not the one the cluster runs"
  "listener['from'] = []|a Run pod can reach the gateway's computer listener"
  "listener['from'].append({'podSelector': {'matchLabels': {'app.kubernetes.io/name': 'ploeg-worker'}}})|a Run pod can reach the gateway's computer listener"
  "pods.clear()|0 Run pods are offered to people's own computers and 1 ingress rules"
)
refuses() { # <mutate function> <bootstrap keys> <mutation|expected>
  local mutation=${3%%|*} expected=${3#*|}
  "$1" "$work/mutated.yaml" "$mutation"
  if out=$(check "$work/mutated.yaml" "$2"); then
    echo "the credential gateway check passed a Run pod after: $mutation" >&2
    exit 1
  fi
  if ! grep -qF -- "$expected" <<<"$out"; then
    echo "the credential gateway check refused '$mutation' for the wrong reason (want '$expected'):" >&2
    echo "$out" >&2
    exit 1
  fi
}
for case in "${cases[@]}"; do refuses mutate "$keys" "$case"; done
if ! out=$(check "$work/own-computer.yaml" "$own_computer_keys"); then
  echo "the credential gateway check refuses the render that offers people's own computers:" >&2
  echo "$out" >&2
  exit 1
fi
for case in "${own_computer_cases[@]}"; do refuses mutate_own_computer "$own_computer_keys" "$case"; done
