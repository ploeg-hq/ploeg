# Metrics and alerts

ploegd serves Prometheus metrics at `GET /metrics` on its HTTP port, next to `/healthz` and `/readyz`. The alerts below are an optional `PrometheusRule` in the [chart](../../ops/helm/ploeg/values.yaml). Enabling it does not change what ploegd does. It only tells you when something has gone wrong.

## How the metrics are produced

The gauges are computed from the database when Prometheus scrapes them. They are not counters kept in memory, so a ploegd restart does not reset them, and every replica reports the same values. Each result is reused for `PLOEG_METRICS_CACHE_TTL` (default `15s`) so frequent scrapes do not add database load. A negative value turns the cache off. If the database cannot be read, `/metrics` answers `503`, the scrape fails, and Prometheus sets `up` to `0` for the target. Every other alert below goes quiet while that is happening, and [PloegUnreachable](#ploegunreachable) fires.

The exposition is written by hand in the Prometheus text format (`version=0.0.4`). The Prometheus Go client is not a dependency of Ploeg, and a handful of gauges read from SQL does not need a registry, collectors or the process metrics the client would add.

| Metric | Labels | Meaning |
| --- | --- | --- |
| `ploeg_shifts_open` | `team` | Open Shifts |
| `ploeg_shift_idle_seconds_max` | `team` | Longest time an open Shift of the team has gone without Run progress |
| `ploeg_shift_runs_without_pr_max` | `team` | The most finished Runs in any open Shift of the team that has no recorded pull request. Present at `0` for every team with an open Shift |
| `ploeg_work_item_oldest_queued_seconds` | `team` | How long the team's longest-waiting claimable queued Work Item has waited since it last became queued or its backoff ended. Absent for a team with nothing claimable |
| `ploeg_leases_expired` | | Leases past their expiry that the sweep has not released yet. The Lease of a stopped operator execution does not count: it stays until a person cancels or delivers the session |
| `ploeg_lease_overdue_seconds_max` | | How long the most overdue Lease has been expired, or `0` |
| `ploeg_llm_keys_past_ttl` | `state` | Inference Accounts in `issued` or `unknown` whose key TTL has passed |
| `ploeg_llm_key_ttl_overrun_seconds_max` | `state` | How far past its TTL the oldest such account is, or `0` |
| `ploeg_llm_accounts_unsettled` | `state` | Inference Accounts that still hold Shift budget and wait for settlement: `reserved` or `blocked` ones of finished Runs, and `blocked` ones of operator executions that stopped. Both states are always present |
| `ploeg_settled_spend_usd_last_hour` | | Spend settled onto Shifts in the last hour, in USD |
| `ploeg_team_spend_cap_usd` | `team`, `period` | A capped Team's spend cap for its period ([ADR-0162](../adrs/0162-a-team-spends-at-most-its-cap-per-period-and-a-claim-over-it-starts-nothing.md)), in USD. Absent for a Team without a cap |
| `ploeg_team_period_spend_usd` | `team`, `period`, `kind` | A capped Team's spend in its current UTC period, in USD: `settled` since the period started, or `held` by its Runs now. A claim whose hold would take their sum over `ploeg_team_spend_cap_usd` starts nothing |
| `ploeg_runs_finished_total` | `team`, `role`, `outcome`, `reason` | Runs ever finished, by Team, Role and outcome. `reason` is the failure reason of a `failed` Run and empty otherwise. A counter. Every Team and Role with a Run carries `outcome="failed"` for every known reason, at `0` until a Run fails that way. An outcome or reason Ploeg does not know is reported as `other` |
| `ploeg_runs_failed_total` | `reason` | Runs ever recorded failed with each failure reason. A counter: Runs are never deleted. Every known reason is present at `0`. Kept for one release beside `ploeg_runs_finished_total`, which replaces it ([ADR-0076](../adrs/0076-run-health-is-observable-by-team-and-role-through-one-correlation-key.md)); move dashboards and rules to `sum by (reason) (ploeg_runs_finished_total{outcome="failed"})` |
| `ploeg_runs_without_observed_delivery_last_day` | `source` | Runs finished in the last day whose report had no delivery record from the worker (`legacy`) or one that named another forge, repository, branch or pull request (`mismatch`) |
| `ploeg_shadow_reviews_total` | `team`, `role`, `primary`, `shadow` | Finished shadow Runs ([ADR-0096](../adrs/0096-a-shadow-reader-records-its-verdict-and-never-acts.md)) by Team and shadow Role, with the verdict the Round's acting readers gave (`primary`) and the shadow's own (`shadow`), each `approve`, `request_changes` or `none`. A counter. Absent until a shadow Run finishes. See [reading shadow reviews](#reading-shadow-reviews) |
| `ploeg_runs_briefed_total` | `team`, `role`, `notes` | Finished Runs that recorded their briefing ([ADR-0124](../adrs/0124-agents-communicate-through-a-blackboard-of-four-owned-sources-that-ploeg-reads-at-a-version-vector.md)), by Team, Role and whether it held any Work Item Note (`with` or `without`). A counter. See [briefings](briefings.md) |
| `ploeg_run_briefed_notes_total` | `team`, `role` | Work Item Notes those Runs were briefed with. A counter |
| `ploeg_pull_request_fits_total` | `team`, `role`, `result` | Finished Runs whose delivery was merged on trial with the other open pull requests ([ADR-0226](../adrs/0226-a-writing-run-fits-its-pull-request-beside-the-others-that-are-open-before-review.md), proposed), by Team, Role and what came of it. `result` is `alone` (no other changes its files), `fits`, `fits_after_turn` (it conflicted and its agent solved it), `conflicts`, `conflicts_after_turn` (its agent did not solve it) or `unknown` (the others could not be compared). A counter. Absent for a Team without `fitOpenPullRequests`. See [how often pull requests get in each other's way](#how-often-pull-requests-get-in-each-others-way) |
| `ploeg_pull_request_conflicts_total` | `team` | How often a delivered pull request came to conflict with its base branch, as the forge reported it. A counter, for every Team |
| `ploeg_runs_pending_outside_allowlist` | `team`, `role`, `harness` | Pending Runs that store a Harness the current allowlist of their Role no longer contains, so no workload claims them ([ADR-0099](../adrs/0099-each-allowed-harness-runs-in-its-own-workload-and-the-claim-selects-on-it.md)). ploegd moves the ones nobody chose a Harness for at its next sweep. Absent when there are none. The Teams read shows the same counts as `pendingByHarness` |
| `ploeg_awaiting_review_with_unsuccessful_ci` | | Work Items in `awaiting_review` whose open pull request's head CI, as last read from the forge, is not `success` ([ADR-0119](../adrs/0119-a-pull-request-is-ready-for-review-only-when-the-forges-ci-passed-on-its-head.md)). A pull request whose forge reported no checks does not count. Should stay at `0` |
| `ploeg_tracker_webhooks_missing` | `tracker` | Configured Vikunja projects or ClickUp Lists with no assignment webhook to Ploeg |
| `ploeg_tracker_webhooks_unchecked` | `tracker` | Configured Vikunja projects or ClickUp Lists the webhook check could not read |
| `ploeg_tracker_webhook_check_timestamp_seconds` | `tracker` | Unix time of the tracker's last webhook check |
| `ploeg_db_pool_connections` | `state` | Connections in this ploegd's database pool: `acquired`, `idle` or `constructing`. Their sum is the pool's open connections |
| `ploeg_db_pool_max_connections` | | Most connections the pool may open (`PLOEG_DB_MAX_CONNS`, or `pool_max_conns` in the URL) |
| `ploeg_db_pool_acquires_total` | | Successful connection acquisitions. A counter |
| `ploeg_db_pool_acquire_seconds_total` | | Time spent in those acquisitions, waits included. A counter |
| `ploeg_db_pool_empty_acquires_total` | | Acquisitions that had to wait because no idle connection was free. A counter |
| `ploeg_db_pool_empty_acquire_wait_seconds_total` | | Time those acquisitions waited. A counter |
| `ploeg_db_pool_canceled_acquires_total` | | Acquisitions abandoned because their request or loop ended first. A counter |
| `ploeg_db_pool_new_connections_total` | | Connections the pool opened. A counter |
| `ploeg_db_pool_destroyed_connections_total` | `reason` | Connections closed for reaching their maximum lifetime (`lifetime`) or idle time (`idle`). A counter |
| `ploeg_provider_api_requests_total` | `provider` | Tracker and forge API calls this ploegd sent, retries included. A counter |
| `ploeg_provider_api_rate_limited_total` | `provider` | Calls the tracker or forge answered with 429. A counter |
| `ploeg_provider_api_retries_total` | `provider` | Calls sent again after a 429, or a 503 with `Retry-After`. A counter |
| `ploeg_provider_api_throttled_total` | `provider`, `outcome` | Calls held by the client-side rate limit: `delayed` waited for a slot, `refused` failed because the wait was longer than 5 s or than the call's deadline. A counter |
| `ploeg_sweep_pass_last_duration_seconds` | `loop` | How long the last finished pass of each background sweep loop took: `expiry`, `credentials`, `shifts`, `tool_calls` or `orphans` |
| `ploeg_sweep_pass_duration_seconds_total` | `loop` | Time spent in finished passes of each sweep loop. A counter |
| `ploeg_sweep_passes_total` | `loop` | Finished passes of each sweep loop. A counter |

Run progress means a Run of the Shift starting or finishing, or a checkpoint on its Work Item. A Run that ended `failed` made no progress, so neither its start nor its finish counts: a Shift whose Runs are killed one after another stays idle. Opening the Shift also counts. Lease and deadline renewals do not count, because a hung harness keeps renewing. The Shift of an operator execution counts in `ploeg_shifts_open` but not here: a person moves it on, and may leave a paused session for days. A key's TTL is measured from the Run's start, which comes a few seconds before the key is minted. `ploeg_runs_failed_total{reason="credential_leak"}` counts Runs whose forge traffic, pushed commits or reported outcome carried one of the Run's credentials or its canary. Every increase needs a person: rotate the credential and read the commits the Run left on its branch. [PloegCredentialLeak](#ploegcredentialleak) alerts on it. Settled spend is the sum of trusted reconciliation deltas (`llm.reconciled` in the audit log) plus the `costUsd` that finished Shift Runs without a managed Inference Account reported. A managed Run's own cost report is not counted, because it is not settlement. A Shift's pull request is recorded when Ploeg stores the forge's facts about it: a row in `pull_requests` for the Shift, or an open one for its Work Item. Every finished Run counts toward `ploeg_shift_runs_without_pr_max`, readers included. A queued Work Item's wait starts at its last state change (`work_items.updated_at`), so a Work Item that goes back to `queued` after a failed Run starts waiting again; an assignment webhook redelivery also resets it. `ploeg_llm_accounts_unsettled` uses the predicate of the settlement sweep without its quiet period, so a `blocked` account appears for up to `PLOEG_LLM_SETTLE_AFTER` in normal operation. A `legacy` Run comes from a worker older than [ADR-0059](../adrs/0059-delivery-facts-come-from-the-forge-never-from-the-agents-outcome.md); when the gauge has read zero for two weeks, the older-worker path can go. A `mismatch` Run is a worker or caller reporting delivery for something other than its own branch; it parks the Work Item for a person. The three tracker webhook series appear only once a webhook check has finished, and only when the Vikunja URL and token are configured. See [tracker configuration](board.md).

The `ploeg_db_pool_*` series are the exception to the database-computed rule: they are the pool counters of the ploegd process that answers the scrape, read without database I/O, never cached, and reset when ploegd restarts. A steadily rising `ploeg_db_pool_empty_acquires_total` means requests wait for a connection: the pool is too small for the load, or a connection is held too long. No alert reads them yet. The `ploeg_provider_api_*` series are process counters too, kept by [apilimit](../../pkg/apilimit/apilimit.go). A rising `ploeg_provider_api_rate_limited_total` means a tracker or forge is refusing Ploeg's calls; a rising `refused` outcome means the client-side limit is shedding calls that the next sweep retries.

The `ploeg_sweep_*` series are in-process too, kept by the ploegd that answers the scrape and reset when it restarts. A loop appears after its first finished pass. A pass that never finishes does not show in its duration, so watch `ploeg_sweep_passes_total{loop="expiry"}` stop rising as well. The five loops are described in [the architecture](../architecture.md#4-claims-interruption-and-recovery).

`/metrics` has no authentication, the same as `/readyz`. It exposes team names and aggregate spend. It exposes no tokens, Work Item titles or per-Run data. If the ploegd port is reachable from outside the cluster, block the path at that ingress.

### Counters across a restart

`ploeg_runs_finished_total`, `ploeg_runs_failed_total` and the other counters ploegd computes from its database keep their total when ploegd restarts. The series does not go on: the new pod has another `pod` and `instance`, and its series starts at the old total instead of at zero. `increase()` and `rate()` work on one series at a time, so on these counters they mislead after every restart and every upgrade:

- On VictoriaMetrics, `increase()` counts the first value of a new series as growth. Every failure the installation ever had looks new.
- On Prometheus, `increase()` does not see a failure that is recorded while the pods change places.
- While two ploegd pods answer, a sum of `increase()` counts one failure twice.

Compare the highest total with the lowest one instead, across all pods. The alerts below call this `growth`:

```promql
max by (team, role, reason) (max_over_time(ploeg_runs_finished_total{outcome="failed"}[1h]))
  - min by (team, role, reason) (min_over_time(ploeg_runs_finished_total{outcome="failed"}[1h]))
```

This works because Ploeg never deletes a Run, so the totals only go up. The process counters (`ploeg_db_pool_*`, `ploeg_provider_api_*`, `ploeg_sweep_*`) do start at zero in a new pod, so `increase()` is right for those.

### How often pull requests get in each other's way

Two numbers belong together. `ploeg_pull_request_fits_total` says what Ploeg found and solved before a person was asked to review. `ploeg_pull_request_conflicts_total` says what still went wrong after that, so it is the one that has to go down. It counts for every Team, so you can read it before you turn `fitOpenPullRequests` on.

How many of the conflicts an agent got a further turn for did it solve, over 30 days:

```promql
sum by (team) (max by (team, role) (max_over_time(ploeg_pull_request_fits_total{result="fits_after_turn"}[30d]))
  - min by (team, role) (min_over_time(ploeg_pull_request_fits_total{result="fits_after_turn"}[30d])))
/
sum by (team) (max by (team, role, result) (max_over_time(ploeg_pull_request_fits_total{result=~".*_after_turn"}[30d]))
  - min by (team, role, result) (min_over_time(ploeg_pull_request_fits_total{result=~".*_after_turn"}[30d])))
```

The operator API serves the same counts per Team in `/summary` under `fits`. Each delivery that met another pull request also writes an audit row `pull_request.fit_tried` with the result as its `reason`, so the events of a Work Item show it. No alert fires on them: a conflict that is left goes to review with the order in which to merge.

The numbers are about text. Two changes that merge can still break each other, and only CI or the merge queue on the merged result finds that.

## Enable the alerts

Both objects need the Prometheus Operator CRDs (`monitoring.coreos.com/v1`), and both are off by default:

```yaml
monitoring:
  serviceMonitor:
    enabled: true
    labels: {release: kube-prometheus-stack}   # whatever your Prometheus selects on
  prometheusRule:
    enabled: true
    labels: {release: kube-prometheus-stack}
    runbookBaseUrl: https://docs.example/ploeg/ops/alerts/
```

Every alert matches ploegd's series with `job="<release>",namespace="<release namespace>"`. The chart's ServiceMonitor produces exactly those labels. If you scrape some other way, set `monitoring.prometheusRule.selector` to your own matchers, such as `job="ploegd"`. Every alert has `enabled`, `for` and `severity`, and the thresholds are listed with each alert below. [`ci/monitoring-values.yaml`](../../ops/helm/ploeg/ci/monitoring-values.yaml) renders every alert, and its golden shows the output.

Every alert has a demonstrated trigger. [`ci/alert-rules-test.yaml`](../../ops/helm/ploeg/ci/alert-rules-test.yaml) feeds `promtool test rules` synthetic series against the rule the chart renders with its default values, and checks, for each alert, the input that makes it fire with its labels and annotations, and at least one input where it must stay quiet: below the threshold, before `for` has passed, another label, or another job. `mise run test-alert-rules` runs it, and so does `mise run verify` in CI. The script fails when an alert the chart renders has no test group of its own, so a new alert needs its test in the same change. A changed threshold or `for` in `values.yaml` fails the test until the test changes with it.

Every alert carries a `namespace` label with the namespace of the release, so Alertmanager can route it and you can tell two installations apart.

The SQL below is for `psql` against the Ploeg database. It only reads.

## PloegUnreachable

`(max(up) or vector(0)) == 0`. Default: `for: 5m`, critical.

No ploegd answers a scrape. Either ploegd does not run, or it cannot read its database, in which case `/metrics` answers `503`. While it lasts no ticket is taken in, no agent starts and no work is settled. All other alerts on this page read ploegd's own series, so they are silent and this is the only one you get. It also fires when Prometheus does not know ploegd at all, because then nothing on this page can fire: the ServiceMonitor is off, or its labels are not the ones your Prometheus selects on.

**Check first:** `kubectl get pods` in the release's namespace. A ploegd that restarts names its reason in `kubectl logs --previous`. A pod that runs but is not ready usually cannot reach PostgreSQL, and `/readyz` says so. With a healthy ploegd, open the target in Prometheus under Status, Target health: a missing target is a label or a namespace Prometheus does not select, and a refused one is a NetworkPolicy without a rule for Prometheus.

## PloegConnectionBroken

`sum by (kind) (ploeg_connections{state=~"invalid|token_missing"}) > 0`. Default: `for: 5m`, critical.

A tracker or forge connection that a person made at runtime lost its access: `invalid` when the vendor refuses it, such as a revoked or expired token or an account that was blocked, and `token_missing` when Ploeg no longer finds its secret in the secret store. The `kind` label names the vendor. Runs on repositories behind a broken forge connection fail, and tickets on Lists behind a broken tracker connection are not taken in. A connection that waits for someone's consent does not count. A forge or tracker that the configuration connects has no series here; its failures show as [PloegRunsFailingRepeatedly](#ploegrunsfailingrepeatedly).

**Check first:** which connection it is and why. The person who made it, or any operator with the rights to, reconnects it where it was made ([connect trackers and forges](../how-to/let-operators-connect-trackers-and-forges.md)).

```sql
SELECT id, kind, instance, state, invalid_reason, created_by, last_probe_at
FROM connections WHERE removed_at IS NULL AND state IN ('invalid', 'token_missing');
```

## PloegShiftStuck

`max by (team) (ploeg_shift_idle_seconds_max) > idleHours × 3600`. Default: 6 hours, `for: 15m`, warning.

A Shift has been open for longer than the threshold without any Run starting, finishing or checkpointing. Usually its next Run is pending and no worker claims it: the executor is not scaling for that team and Role, or pods are failing before they claim. It can also be a Run that is running and renewing but doing nothing.

A Shift whose Runs keep failing does not reset the clock, because a failed Run is not progress. [PloegRunsIdleKilled](#ploegrunsidlekilled) and [PloegRunsFailingRepeatedly](#ploegrunsfailingrepeatedly) usually fire first in that case.

**Check first:** find the Shift and the state of its Runs.

```sql
SELECT sh.id, sh.work_item_id, sh.round, r.role, r.state, r.started_at, r.expires_at
FROM shifts sh LEFT JOIN agent_runs r ON r.shift_id = sh.id
WHERE sh.closed_at IS NULL AND sh.team = '<team>'
ORDER BY sh.opened_at, r.id;
```

If the Runs are `pending`, look at that team's ScaledJob or CronJob and its recent Jobs. If one is `running`, look at the worker pod's logs. See [managed workers](managed-workers.md) for recovery.

## PloegLeaseExpired

`max(ploeg_lease_overdue_seconds_max) > overdueSeconds`. Default: 300 s, `for: 5m`, warning.

A Lease is past its expiry and has not been released. The sweep (`PLOEG_SWEEP_INTERVAL`, default `15s`) normally releases an expired Lease within one interval, blocks the Run's inference key and revokes its push credential. An overdue Lease means the sweep is not running or is failing. Until it recovers, the Work Item stays locked and the Run may keep its credentials.

**Check first:** ploegd's logs for `lease sweep failed` or `run sweep failed`, and whether the ploegd pod is running at all. Then list the stale Leases:

```sql
SELECT work_item_id, team, run_token, expires_at, renewed_at FROM leases WHERE expires_at < now() ORDER BY expires_at;
```

## PloegModelKeyPastTTL

`max by (state) (ploeg_llm_key_ttl_overrun_seconds_max) > graceSeconds`. Default: 900 s, `for: 5m`, critical.

An Inference Account is still `issued` or `unknown` after its key's TTL has passed. Normally a finished or expired Run moves its account to `blocked` and then `reconciled`. A session that is paused keeps its key `issued`, so that it can be resumed, until five minutes after the key's TTL; then the sweep blocks it too. `issued` means the block was never recorded. `unknown` means Ploeg does not know whether a key was minted. The block sweep retries these accounts. It moves an account to `blocked` once the gateway confirms that the key is blocked, or that it holds no key for the account: no key carries the account's alias in `/key/list`, and `/key/info` answers `404` for the recorded key identity. The `llm.blocked` audit event records that answer as `evidence` with `gatewayKeyAbsent: true`. An account that stays in these states therefore has a key the gateway still holds, or a gateway that cannot answer. Ploeg cannot confirm that such a key is unusable. The settlement sweep never settles these states, so the account also keeps its budget hold until it is blocked or reconciled.

**Check first:** find the accounts, then check each alias on the gateway.

```sql
SELECT a.run_token, a.alias, a.state, a.gateway_key_id, a.ttl_seconds, r.started_at, r.state AS run_state
FROM run_llm_accounts a JOIN agent_runs r USING (run_token)
WHERE a.state IN ('issued', 'unknown')
  AND r.started_at + make_interval(secs => a.ttl_seconds) < now();
```

Without a database session, `GET /api/v1/operator/unsettled-accounts` lists these accounts once their Run has finished, and `GET /api/v1/operator/runs/{runId}/accounting` (or `ploeg_run_spend`) gives each one's state, alias, Hold and `llm.*` events ([Investigate a Run's spend](../how-to/investigate-a-runs-spend.md#2-read-the-runs-account-and-hold)).

Look each alias up in LiteLLM. Then follow [reconcile uncertainty](managed-workers.md#reconcile-uncertainty): confirm the block through the controller, keep the alias and its spend logs, and do not delete the key by hand, because its spend logs are the settlement evidence.

## PloegSpendSpike

`max(ploeg_settled_spend_usd_last_hour) > usdPerHour`. Default: 20 USD, `for: 0m`, warning.

More spend was settled in the last hour than the threshold. This counts settled spend, so it lags live gateway spend by the settlement quiet period (`PLOEG_LLM_SETTLE_AFTER`, default `15m`). Use the gateway's own budget alerts for real-time limits. One late reconciliation of a large blocked account can also trigger it, and so can a correction that charges late spend-log entries inside `PLOEG_LLM_CORRECTION_WINDOW`.

**Check first:** which Runs the spend came from.

```sql
SELECT l.at, l.work_item_id, (l.detail->>'delta')::numeric AS usd, l.detail->>'evidence' AS evidence
FROM audit_log l WHERE l.action = 'llm.reconciled' AND l.at > now() - interval '1 hour'
ORDER BY usd DESC;
```

If one Work Item or team accounts for most of it, compare that Shift's `budget` and `spent` with the team's budget in the chart values. If the threshold is simply below your normal hourly load, raise `usdPerHour`.

## PloegTrackerWebhookMissing

`max(ploeg_tracker_webhooks_missing) > 0`. Default: `for: 15m`, warning.

At the last hourly check, at least one configured Vikunja project had no webhook sending `task.assignee.created` to Ploeg, or one configured ClickUp List had no live Workspace webhook sending `taskAssigneeUpdated`, `taskStatusUpdated` and `taskUpdated` to Ploeg. The `tracker` label says which. This is the same count `/readyz` reports as `vikunjaWebhooks.missingProjects` and `clickupWebhooks.missingProjects`. Assignments on those boards never reach Ploeg, and nothing else will tell you.

**Check first:** ploegd's warning log from the check, which names each project or List. Then add the webhook in the tracker, or for Vikunja set `PLOEG_VIKUNJA_WEBHOOK_REGISTER=true` as described in [tracker configuration](board.md). A non-zero `ploeg_tracker_webhooks_unchecked` means the check could not read some boards. That is usually a token without access to them.

## PloegCredentialLeak

`max(growth(ploeg_runs_failed_total{reason="credential_leak"}[15m])) > 0`, with [growth](#counters-across-a-restart) by `reason`. Default: `for: 0m`, critical.

A Run ended `failed` with `credential_leak`: the forge proxy saw the Run's real model key, real forge token or canary in a forge API request, or the worker found one in the commits the Run pushed or in the outcome it reported (summary, findings, questions, proposed work and learnings). A value encoded as base64, hexadecimal or for a URL counts too. The worker refused the request and every later forge write of the Run, and replaced the outcome with one that carries nothing the agent wrote. The commits it had already pushed stay on its branch.

**Check first:** ploegd's ERROR line `credential leak: the Run's output carried one of its credentials`, which names the Run's trace, the Work Item, the credential kind and the route. Rotate that Run's credentials: revoke its model key in LiteLLM if it is still live, and its forge token (a per-Run push token is revoked when the Run settles; the shared builder token is not). Then read the commits on the Run's branch and any pull request it opened before the leak. ploegd has already parked the Work Item at `needs_human` with close reason `credential_leak`, and closed the branch's open pull request with one comment ([ADR-0105](../adrs/0105-a-credential-leak-parks-the-work-item-and-closes-its-pull-request.md)); the branch stays. An audit row `pull_request.leak_close_failed` means the close did not happen, so close that pull request yourself. Reassign the Work Item only once the credential is rotated.

```sql
SELECT r.id, r.finished_at, w.external_id, r.summary
FROM agent_runs r JOIN work_items w ON w.id = r.work_item_id
WHERE r.failure_reason = 'credential_leak'
ORDER BY r.finished_at DESC LIMIT 10;
```

## PloegRunsIdleKilled

`sum by (team) (growth(ploeg_runs_finished_total{outcome="failed",reason=~"idle|timeout"}[window])) >= kills`, with [growth](#counters-across-a-restart) by `team, role, reason`. Default: 2 kills in `2h`, `for: 0m`, warning.

At least two Runs of the team were stopped by the harness watchdog: `idle` is `PLOEG_HARNESS_IDLE_TIMEOUT` (no output and no model call), `timeout` is `PLOEG_HARNESS_TIMEOUT` or the ACP prompt limit (total time). Each kill throws away the Run's work and its spend, and the Round retries the Role. A writing Run that timed out without changing anything is not counted here: it ends `stuck` and its Work Item waits for a person ([ADR-0214](../adrs/0214-a-writing-run-that-runs-out-of-time-without-a-change-waits-for-a-person.md)). In [Work Item 138](../research/2026-09-29-incident-work-item-138.md), a harness that printed nothing while it worked died at every attempt.

**Check first:** whether the killed Runs were busy or hung. Their model calls in the gateway's spend logs (the alias is the Run's trace) show a busy Run. Then decide between a longer timeout for that Team and Role, and pausing the Team.

```sql
SELECT r.id, r.work_item_id, r.role, r.failure_reason, r.started_at, r.finished_at - r.started_at AS lived, r.summary
FROM agent_runs r
WHERE r.team = '<team>' AND r.failure_reason IN ('idle', 'timeout') AND r.finished_at > now() - interval '2 hours'
ORDER BY r.finished_at;
```

## PloegRunsFailingRepeatedly

`sum by (team, role) (growth(ploeg_runs_finished_total{outcome="failed"}[window])) >= failures`, with [growth](#counters-across-a-restart) by `team, role, reason`. Default: 3 failures in `1h`, `for: 0m`, critical.

One Role of one team failed three or more Runs within the hour, whatever the reason. Each Shift retries a failed Role up to its attempt limit, so repeated failure burns attempts and spend across every Work Item the Role touches.

**Check first:** the reasons. `max by (reason) (max_over_time(ploeg_runs_finished_total{team="<team>",role="<role>",outcome="failed"}[1h])) - min by (reason) (min_over_time(ploeg_runs_finished_total{team="<team>",role="<role>",outcome="failed"}[1h]))` splits them. `infra_node`, `infra_llm` and `lease_lost` point at the cluster or the gateway; `agent_error`, `budget`, `idle` and `timeout` point at the harness, its model or its limits. `shared_budget_spent` means a LiteLLM team, user or wider budget is spent: the Work Item already parked at `needs_human` with whose budget in its reason, so raise or reset that budget and restart the item ([ADR-0111](../adrs/0111-a-spent-litellm-budget-wider-than-the-runs-key-parks-the-work-item.md)). Read the newest Run's summary:

```sql
SELECT r.id, r.work_item_id, r.failure_reason, r.finished_at, r.summary
FROM agent_runs r
WHERE r.team = '<team>' AND r.role = '<role>' AND r.outcome = 'failed' AND r.finished_at > now() - interval '1 hour'
ORDER BY r.finished_at DESC;
```

## PloegSandboxStartFailing

`sum by (team) (growth(ploeg_runs_finished_total{outcome="failed",reason="infra_node"}[window])) > 0`, with [growth](#counters-across-a-restart) by `team, role, reason`. Default: `30m`, `for: 0m`, warning.

A Run of the team failed with `infra_node`: its sandbox or pod did not become ready within `PLOEG_SANDBOX_START_TIMEOUT`, the node failed under it, or the forge did not answer or refused Ploeg. The Run's summary says which. For a sandbox that did not start, the launcher fails whichever Run of the team and Role is pending, so the failed Run may belong to another Work Item than the one that waited. These failures use the infrastructure retry budget, not the agent's attempts, so the cost is time.

**Check first:** whether the team's sandbox pods schedule. Look for `Pending` pods and `FailedScheduling` events in the worker namespace, and compare the Run's CPU and memory requests with free node capacity. When the summary names the forge, check that `ploegd` and the worker pods reach it; the work continues by itself once they do.

## PloegShiftNoDelivery

`max by (team) (ploeg_shift_runs_without_pr_max) >= runs`. Default: 3 Runs, `for: 15m`, warning.

An open Shift of the team has finished three or more Runs and has no recorded pull request. Retries, killed builders and reviewers of a branch that was never pushed all count. A builder that exits without a pull request is recorded `no_change_needed`, so this can also be a Shift whose Runs all look successful.

**Check first:** the Shift's Runs and their outcomes.

```sql
SELECT sh.id AS shift, sh.work_item_id, r.id, r.round, r.role, r.outcome, r.failure_reason, r.summary
FROM shifts sh JOIN agent_runs r ON r.shift_id = sh.id
WHERE sh.closed_at IS NULL AND sh.team = '<team>' AND r.state = 'finished'
  AND NOT EXISTS (SELECT 1 FROM pull_requests p WHERE p.shift_id = sh.id
      OR (p.work_item_id = sh.work_item_id AND COALESCE(p.state, 'open') = 'open'))
ORDER BY sh.id, r.id;
```

If a pull request exists on the forge but not here, the forge's facts did not reach Ploeg; check the forge webhook. Otherwise cancel the Shift or give the Work Item to a person.

## PloegQueueStalled

`max by (team) (ploeg_work_item_oldest_queued_seconds) > waitSeconds`. Default: 3600 s, `for: 10m`, warning.

A claimable Work Item of the team has waited more than an hour for a worker. Items in backoff (`next_eligible_at` in the future), operator-owned items and items held for an open tracker dependency (ADR-0123) are not counted. Usually the team's builder slots are all taken (its ScaledJob's `maxReplicaCount`), or the executor is not scaling. A Team at its spend cap looks the same: compare `ploeg_team_period_spend_usd` with `ploeg_team_spend_cap_usd`, or read `spendCap` in `GET /api/v1/operator/teams`. That work starts when the next period begins, or once you raise the cap.

**Check first:** what the team is running and what waits.

```sql
SELECT w.id, w.external_id, w.updated_at, w.attempts,
       (SELECT count(*) FROM agent_runs r WHERE r.team = w.team AND r.state = 'running') AS team_running
FROM work_items w
WHERE w.team = '<team>' AND w.state = 'queued' AND NOT w.operator_owned
  AND (w.next_eligible_at IS NULL OR w.next_eligible_at <= now())
ORDER BY w.updated_at;
```

## PloegSettlementBacklog

`max by (state) (ploeg_llm_accounts_unsettled) > 0`. Default: `for: 1h`, warning.

Inference Accounts of finished Runs, or of operator executions that stopped, have stayed `reserved` or `blocked` for an hour. They still hold Shift budget, so the Shift's pool looks smaller than it is. The settlement sweep settles a `reserved` account at once and a `blocked` one after `PLOEG_LLM_SETTLE_AFTER`; a backlog means the sweep is failing, usually because the gateway's spend logs cannot be read, or that a `blocked` account never stays quiet because its observed spend keeps being raised (see [Investigate a Run's spend](../how-to/investigate-a-runs-spend.md#6-decide-whether-to-wait-or-act)). `GET /api/v1/operator/unsettled-accounts` lists such an account once its Run finished more than an hour ago.

**Check first:** ploegd's logs for settlement errors, then the accounts:

```sql
SELECT r.id, a.alias, a.state, a.updated_at, a.gateway_key_id
FROM run_llm_accounts a JOIN agent_runs r USING (run_token)
WHERE (r.state = 'finished' AND a.state = 'reserved') OR a.state = 'blocked'
ORDER BY a.updated_at;
```

Without a database session, read each listed Run with `GET /api/v1/operator/runs/{runId}/accounting`: `account.updatedAt` and its `llm.observed` events show whether the account keeps changing.

Fix the gateway first; the sweep then clears the backlog itself. When the gateway can no longer answer for an account, follow [reconcile uncertainty](managed-workers.md#reconcile-uncertainty) and settle it from evidence with `POST /api/v1/operator/unsettled-accounts/{runId}/settle` ([how-to](../how-to/investigate-a-runs-spend.md#7-settle-an-account-from-evidence)). Never edit `shifts.spent` or `run_llm_accounts` by hand.

## PloegWorkItemNotesUnwritten

`max(ploeg_work_item_note_oldest_unwritten_seconds) > 86400`. Default: `for: 15m`, warning.

A learning a Run kept has waited more than a day to be settled in Ploeg's database (`PLOEG_NOTES=on`) or written to the Tenant's notes graph, so later Runs of its work cannot read it. The Run's outcome is unaffected: the note waits in `work_item_note_outbox`, and ploegd retries it with a growing delay up to an hour. With notes in the database, a backlog means the note is invalid or ploegd's note loop stopped. With a notes graph, it means ploegd cannot reach Omnigraph, the run actor's token was refused, or the graph lacks the `add_note` stored query. `ploeg_work_item_notes_unwritten` counts the waiting notes.

**Check first:** ploegd's logs for `work item note not written`, then the rows:

```sql
SELECT note_key, attempts, next_attempt_at, last_error
FROM work_item_note_outbox WHERE written_at IS NULL ORDER BY created_at;
```

`last_error` holds the reason or the graph's answer. An HTTP 404 from a stored query means the actor may not invoke it or the bundle does not declare it.

## PloegHarnessOutsideAllowlist

`max by (team, role, harness) (ploeg_runs_pending_outside_allowlist) > 0`. Default: `for: 15m`, warning.

A pending Run stores a Harness that its Role's allowlist no longer contains ([ADR-0098](../adrs/0098-an-operator-admission-may-choose-each-runs-harness-from-its-teams-allowlist.md), [ADR-0099](../adrs/0099-each-allowed-harness-runs-in-its-own-workload-and-the-claim-selects-on-it.md)). Each allowed Harness has its own workload, and the claim and the KEDA query select on the stored Harness, so once a values change removes an entry, nothing claims those Runs and their Work Item waits.

A Run that got the Harness of its Role because nobody chose one does not end up here: at its next sweep ploegd moves it to the Harness and model the Role uses now, logs `moved waiting Runs to the Harness and model their Role uses now`, and writes `run.reselected` to the audit log with both. What stays is a Run whose Work Item names the Harness, because a person chose it, and a Run of a Role whose default Harness a person's own client carries.

**Check first:** which Runs are stranded:

```sql
SELECT r.id, r.work_item_id, r.team, r.role, r.harness_requested, w.harness_requested AS requested
FROM agent_runs r JOIN work_items w ON w.id = r.work_item_id
WHERE r.state = 'pending' AND r.harness_requested = '<harness>' AND r.team = '<team>' AND r.role = '<role>';
```

Then either restore the allowlist entry, so its workload renders again and claims them, or cancel the Work Item with `POST /api/v1/operator/work-items/{id}/cancel`. A Work Item requeued later resolves each new Run against the allowlist in force then, so its Runs fall back to the Role's default.

## PloegAwaitingReviewWithUnsuccessfulCI

`max(ploeg_awaiting_review_with_unsuccessful_ci) > 0`. Default: `for: 90m`, warning.

A Work Item waits for review while its pull request's CI on the forge is not green. The forge CI gate ([ADR-0119](../adrs/0119-a-pull-request-is-ready-for-review-only-when-the-forges-ci-passed-on-its-head.md)) keeps a Shift open until the head's CI passed, and the review reconcile moves an item out of `awaiting_review` when its head CI stops being `success`: it waits up to the route's `ci.waitTimeout` (default `60m`) for pending CI and re-runs cancelled CI once first. The `for:` is longer than that wait, so the alert means the gate did not act: the item's pull request was not read in that time, the forge cannot be read, or the item has no Shift to key its wait on.

**Check first:** ploegd's logs for `forge CI gate` and `review reconcile`, then the items:

```sql
SELECT w.id, w.external_id, p.repo_owner || '/' || p.repo_name AS repo, p.number, p.head_sha, p.ci_state, p.ci_checks, p.ci_captured_at
FROM work_items w JOIN pull_requests p ON p.work_item_id = w.id
WHERE w.state = 'awaiting_review' AND p.ci_state IS NOT NULL AND p.ci_state <> 'success';
```

A `ci_captured_at` that does not move means ploegd no longer reads the pull request; fix the forge connection. A Shift's wait shows in `forge_ci_gates`. A `ci.waitTimeout` longer than the `stuckShift` alert's `idleHours` makes a Shift that waits for CI fire [PloegShiftStuck](#ploegshiftstuck).

## A cluster alert about a failed worker Job

Many clusters alert on every failed Job, such as `KubeJobFailed` of the kube-prometheus-stack, and keep that alert for as long as the Job exists. The chart keeps a failed Job for a day. A worker whose Run a person cancelled or took back completes its Job, and a worker that starts while `ploegd` restarts waits up to a minute for it. What fails a worker Job is a worker that could not claim, one whose settings are wrong, and a pod that Kubernetes removed, for example because its node was drained. In that last case the Work Item is already back in the queue. The last lines of the pod's log say which it was. Delete the Job to clear the alert.

## Reading shadow reviews

Not an alert. A Team whose plan marks a reading Role `shadow: true` runs it beside the reviewer on the same pull request, and its verdict and findings are recorded without acting ([ADR-0096](../adrs/0096-a-shadow-reader-records-its-verdict-and-never-acts.md)). `primary` is the verdict the review loop acted on for that Round: `request_changes` when any acting reader asked for changes, else `approve` when one approved, else `none`. The share of shadow Runs that agreed with the reviewer, per Team and shadow Role:

```promql
sum by (team, role) (ploeg_shadow_reviews_total{primary="approve", shadow="approve"}
  or ploeg_shadow_reviews_total{primary="request_changes", shadow="request_changes"})
/ sum by (team, role) (ploeg_shadow_reviews_total)
```

The metric counts verdicts only. Per Work Item, read the pairs from the database: each row is one shadow Run beside the acting readers of its Round, with both costs.

```sql
SELECT s.work_item_id, s.shift_id, s.round, s.role AS shadow_role,
       s.configured_model AS shadow_model, s.verdict AS shadow_verdict,
       string_agg(p.role || ':' || COALESCE(NULLIF(p.verdict, ''), 'none'), ', ') AS primary_verdicts,
       (s.usage->>'costUsd')::numeric AS shadow_cost_usd,
       sum((p.usage->>'costUsd')::numeric) AS primary_cost_usd
FROM agent_runs s
LEFT JOIN agent_runs p ON p.shift_id = s.shift_id AND p.round = s.round
     AND NOT p.writes AND NOT p.shadow AND p.state = 'finished'
WHERE s.shadow AND s.state = 'finished'
GROUP BY s.id ORDER BY s.finished_at DESC;
```

The operator API serves the same facts without database access: every Run carries `shadow`, and a shadow pairs with the Runs of the same `shiftId` and `round` whose `writes` and `shadow` are false. Compare findings by reading both `findings` fields; Ploeg does not score them. Whether a shadow's `request_changes` was right shows later, when the Work Item merges or a person requests changes.

