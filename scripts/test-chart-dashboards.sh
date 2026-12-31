#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for kind in dashboards operator; do
  helm template ploeg ops/helm/ploeg -f ops/helm/ploeg/ci/required-values.yaml -f "ops/helm/ploeg/ci/grafana-$kind-values.yaml" > "$work/$kind.yaml"
done
uv run --no-project --with pyyaml==6.0.3 python - "$work" <<'PYTHON'
import json
import pathlib
import sys

import yaml

work = pathlib.Path(sys.argv[1])
shipped = {path.stem for path in pathlib.Path('ops/helm/ploeg/dashboards').glob('*.json')}
assert shipped, 'the chart ships no dashboards'


def rendered(kind):
    objects = [o for o in yaml.safe_load_all((work / f'{kind}.yaml').read_text()) if o]
    for o in objects:
        if o['kind'] == 'ConfigMap' and o['metadata'].get('labels', {}).get('grafana_dashboard') == '1':
            (name, content), = o['data'].items()
            assert name.endswith('.json'), f'the sidecar does not read {name}'
            yield o, json.loads(content)
        if o['kind'] == 'GrafanaDashboard':
            yield o, json.loads(o['spec']['json'])


def sources(board):
    for panel in board['panels']:
        for target in panel.get('targets', []):
            yield target['datasource']['uid']
            yield panel['datasource']['uid']
    for variable in board['templating']['list']:
        if 'datasource' in variable:
            yield variable['datasource']['uid']


for kind, uid in (('dashboards', 'my-ploeg-database'), ('operator', 'ploeg-db')):
    found = list(rendered(kind))
    assert {board['uid'] for _, board in found} == shipped, f'{kind}: not every dashboard is rendered'
    for _, board in found:
        assert set(sources(board)) == {uid}, f"{kind}: {board['uid']} reads {set(sources(board))}, not {uid}"

for o, _ in rendered('dashboards'):
    assert o['metadata']['annotations'] == {'grafana_folder': 'Agents of Ploeg'}, 'the folder of a ConfigMap is lost'
folder, = (o for o in yaml.safe_load_all((work / 'operator.yaml').read_text()) if o and o['kind'] == 'GrafanaFolder')
for o, _ in rendered('operator'):
    assert o['spec']['folderRef'] == folder['metadata']['name'], 'a dashboard names another folder'
    assert o['spec']['instanceSelector'] == {'matchLabels': {'dashboards': 'grafana'}}, 'a dashboard goes to another Grafana'
print('chart dashboards: ok')
PYTHON
