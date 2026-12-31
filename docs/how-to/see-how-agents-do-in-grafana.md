---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-12-30
verified_by: "Rendered the chart both ways, loaded all seven dashboards in Grafana 13.4.1 on Ploeg's real schema with invented Runs, and ran every query as ploeg_observer (internal/dashboards)"
---

# See how agents do in Grafana

**Symptom:** you run several agents, and you cannot say which version runs, what keeps going wrong, or why one Run took an hour.

**Goal:** seven dashboards in one Grafana folder that read Ploeg's own database.

| Dashboard | What it answers |
| --- | --- |
| Agents 1: versions and results | Which agent ran in which version on which model, how its Runs ended, and whether a new version made it better or worse |
| Agents 2: what goes wrong | Which tool calls fail and who can repair it: the agent asked wrong, its image or network refused, or the command itself failed. Which programs an image lacks |
| Agents 3: where the time goes | Waiting to start, waiting for the model or waiting for a tool, per agent and per hour of the day |
| Agents 4: what the model reads | Tokens, cache, how full the context gets, and which tool output fills it |
| Agents 5: skills and tools | What an agent was given and what it opened. Skills nobody opens stand on top |
| Agents 6: side by side | Two agents on the same measures, and every task several agents built: whose version was used |
| Agents 7: one Run | Every step of one Run with its time, output size and failure. Every Run number on the other boards opens it |

They show names, times and counts. What an agent ran and what came back stays in the transcript, which dashboards cannot read ([ADR-0235](../adrs/0235-ploeg-keeps-every-tool-call-of-a-run-without-its-text-and-says-why-a-failed-one-failed.md)). To read that as well, [ask Ploeg over MCP](ask-ploeg-from-an-ai-client.md) with `ploeg_run_steps`.

## 1. Give Grafana a login

Follow [Give dashboards and exporters read access](give-dashboards-read-access.md): a login in the role `ploeg_observer`. The dashboards ask for nothing that role cannot read.

## 2. Add the data source

Add a PostgreSQL data source with that login. Note its uid; the dashboards use `ploeg-db` unless you set another one. With the Grafana Operator:

```yaml
apiVersion: grafana.integreatly.org/v1beta1
kind: GrafanaDatasource
metadata:
  name: ploeg-db
spec:
  instanceSelector:
    matchLabels: {dashboards: grafana}
  valuesFrom:
    - targetPath: secureJsonData.password
      valueFrom:
        secretKeyRef: {name: ploeg-grafana, key: password}
  datasource:
    name: Ploeg
    uid: ploeg-db
    type: grafana-postgresql-datasource
    access: proxy
    url: ploeg-db-ro.ploeg.svc:5432
    user: grafana_ro
    jsonData: {database: ploeg, sslmode: require}
    secureJsonData: {password: "${password}"}
```

## 3. Switch the dashboards on

For the dashboard sidecar of the Grafana chart, which reads ConfigMaps:

```yaml
monitoring:
  grafanaDashboards:
    enabled: true
    datasourceUid: ploeg-db
```

The sidecar puts them in their folder when it runs with `folderAnnotation: grafana_folder` and `provider.foldersFromFilesStructure: true`. It has to watch the namespace Ploeg runs in.

For the Grafana Operator:

```yaml
monitoring:
  grafanaDashboards:
    enabled: true
    kind: GrafanaDashboard
    instanceSelector: {dashboards: grafana}
```

Without either, import the files in [`ops/helm/ploeg/dashboards`](../../ops/helm/ploeg/dashboards) by hand.

Verify: open **Agents 1: versions and results**. **Runs** shows a number, and a click on a Run number on **Agents 2** opens that Run.

## How to read them

- **Finished** means the agent delivered something or found nothing to change. **Stuck** means it asked a person. **Agent failed** and **Platform failed** keep an agent's own error apart from a machine or model gateway that went away.
- **Typical** is the median: half of the Runs took less.
- An empty cell means the agent does not report it. `goose` and `hermes`, for example, tell how full their context is and not what they read.
- The figures of Runs that ended before the upgrade fill in by themselves, newest first, as far as their transcripts are still kept.
- Times of day are those of the database, usually UTC.

## Change them

The dashboards are generated from [`internal/dashboards`](../../internal/dashboards). `mise run dashboards-preview` shows them in a local Grafana on invented Runs, and `mise run dashboards` writes them after a change. `go test ./internal/dashboards/` runs every query as `ploeg_observer` against the current schema, so a migration cannot break a panel unseen.

## Symptom, cause, fix

| Symptom | Likely cause | Fix |
| --- | --- | --- |
| `permission denied for view run_facts` | ploegd has not started since the role was created | Restart ploegd; it applies the grants at every boot |
| `relation "run_facts" does not exist` | The dashboards are newer than ploegd | Upgrade Ploeg; the chart brings both |
| Every panel says the data source was not found | The uid of the data source differs | Set `monitoring.grafanaDashboards.datasourceUid` |
| Runs show, and every panel about tool calls is empty | `PLOEG_RUN_TRANSCRIPTS=off`, or ploegd is still reading older transcripts | Switch transcripts on, or wait: ploegd reads 100 Runs every 20 seconds |
| The dashboards are in the folder General | The sidecar does not read the folder annotation | Set `folderAnnotation` and `foldersFromFilesStructure` on the sidecar |
