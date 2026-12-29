---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-09-23
verified_by: "Read pkg/store/{store,shift,operator_execution}.go (Claim, ClaimRole, Renew, ExpireLeases, ExpireRuns, CloseShift), pkg/shiftengine/engine.go, pkg/worker/worker.go (renewLoop), cmd/ploegd/{main,sweep}.go, migrations 0001, 0008, 0013 and ops/helm/ploeg"
---

# Recover a stuck Lease or Run

**Symptom:** a Work Item stays `active` (called `leased` before [ADR-0093](../adrs/0093-the-working-state-is-active-and-budget-kept-back-is-a-hold.md)) long after its worker pod is gone, a Run stays `running` or `pending` for hours, or a writing Run in a new Round never starts.

**Goal:** get every Run to a finished state through Ploeg's own sweeper, so the Lease is dropped, the gateway key is blocked, the push credential is revoked and the Work Item moves on. Edit rows by hand only where this page says to.

Read [Before you start](index.md#before-you-start) for names and the database session.

## How recovery normally happens

You rarely need this runbook, because the sweeper in `ploegd` does the work every `PLOEG_SWEEP_INTERVAL` (15 seconds in the chart) ([sweep.go](../../cmd/ploegd/sweep.go)):

- A worker renews its Run's deadline every third of `PLOEG_LEASE_TTL` (5 minutes in the chart). After three failed renewals it cancels its own Run ([worker.go](../../pkg/worker/worker.go)).
- `ExpireRuns` finishes every `running` Run whose `expires_at` has passed: outcome `failed`, `failure_reason = 'lease_lost'`. It drops the writer's Lease, blocks the Run's gateway key and revokes its push credential ([shift.go](../../pkg/store/shift.go)). Runs that belong to an operator execution (an operator consumer's session) are skipped here; operator execution reconciliation handles them.
- `ExpireLeases` does the same for Leases outside a Shift (`shift_id IS NULL`), then re-queues the Work Item with backoff, or marks it `stale` after repeated infrastructure failures ([store.go](../../pkg/store/store.go)).
- The Shift engine then advances the Round. A failed writer re-opens its own Round, up to a cap ([ADR-0019](../adrs/0019-a-failed-writing-run-reopens-its-round.md)).
- When the cluster, the forge or the model gateway fails a Role of a planned Round for the second time, the Round waits 1, 5, 15 and then 60 minutes before the next attempt. The Work Item stays `active` without a `pending` or `running` Run, and `ploegd` logs `its Round waits before the next attempt` with `retry_in`. Fix the cause; the work goes on by itself. To retry sooner, cancel the Work Item and assign the ticket again.
- A Team without a plan has one Run per Shift, so its Shift closes and the Work Item is queued again. A failure of the forge, the model gateway or the cluster spends no attempt and waits out a backoff of 1, 5, 15 and then 60 minutes; `next_eligible_at` says until when. To retry sooner, once the cause is fixed, re-assign the ticket. While the [connection](let-operators-connect-trackers-and-forges.md) of the repository no longer works, the sweep keeps `next_eligible_at` a few minutes ahead and nothing is tried. After a reconnect the item goes on at the next sweep.

So a "stuck" Run usually means one of three things: the sweeper is not running, the worker is alive and still renewing, or nothing ever claimed a `pending` Run.

## 1. Check that the sweeper runs

```sh
kubectl -n ploeg get deployment ploeg
kubectl -n ploeg logs deployment/ploeg --since=15m \
  | grep -E 'sweep failed|lease expired|run deadline expired|evaluate failed'
```

`lease sweep failed` or `run sweep failed` means the sweep cannot write to the database. Go to [Restore after a database outage](restore-after-a-database-outage.md). If `ploegd` is not ready, fix that first: nothing below works without the sweeper.

## 2. Find overdue and long-running work

Overdue Leases and Runs. With a healthy sweeper this returns nothing for longer than one interval:

```sql
SELECT 'lease' AS kind, l.work_item_id, l.shift_id, r.id AS run_id, l.team, r.role,
       l.expires_at, now() - l.expires_at AS overdue_by
FROM leases l LEFT JOIN agent_runs r USING (run_token)
WHERE l.expires_at < now()
UNION ALL
SELECT 'run', r.work_item_id, r.shift_id, r.id, r.team, r.role,
       r.expires_at, now() - r.expires_at
FROM agent_runs r
WHERE r.state = 'running' AND r.expires_at < now()
ORDER BY overdue_by DESC;
```

Every running Run, oldest first:

```sql
SELECT r.id AS run_id, r.work_item_id, w.state AS item_state, r.shift_id,
       r.team, r.role, r.round, r.writes, r.started_at,
       now() - r.started_at AS running_for, r.expires_at,
       l.renewed_at AS lease_renewed_at,
       EXISTS (SELECT 1 FROM operator_executions e WHERE e.run_id = r.id) AS operator_run
FROM agent_runs r
JOIN work_items w ON w.id = r.work_item_id
LEFT JOIN leases l ON l.run_token = r.run_token
WHERE r.state = 'running'
ORDER BY r.started_at;
```

Pending Runs that no worker has claimed:

```sql
SELECT r.team, r.role, count(*) AS pending, min(s.opened_at) AS oldest_shift_opened
FROM agent_runs r JOIN shifts s ON s.id = r.shift_id
WHERE r.state = 'pending' AND s.closed_at IS NULL
GROUP BY r.team, r.role
ORDER BY oldest_shift_opened;
```

Inconsistent rows. Both queries should return nothing; no sweep repairs what they find:

```sql
-- A Shift Lease whose Run is no longer running.
SELECT l.work_item_id, l.shift_id, r.id AS run_id, r.state AS run_state
FROM leases l LEFT JOIN agent_runs r USING (run_token)
WHERE l.shift_id IS NOT NULL AND (r.id IS NULL OR r.state <> 'running');

-- A Work Item marked active with no Lease, no live Run and no live Shift.
SELECT w.id, w.team, w.updated_at
FROM work_items w
WHERE w.state = 'active' AND NOT w.operator_owned
  AND w.updated_at < now() - interval '10 minutes'
  AND NOT EXISTS (SELECT 1 FROM leases l WHERE l.work_item_id = w.id)
  AND NOT EXISTS (SELECT 1 FROM agent_runs r
                  WHERE r.work_item_id = w.id AND r.state IN ('pending', 'running'))
  AND NOT EXISTS (SELECT 1 FROM shifts s
                  WHERE s.work_item_id = w.id AND s.closed_at IS NULL);
```

## 3. Match the Run to its pod

The queries below use psql variables. Set them from the rows you found, for example `\set item 42` for the Work Item id and `\set run 1234` for the Run id. The latest checkpoint records the pod and node that wrote it:

```sql
SELECT phase, branch, pr_url, pod_uid, node_name, created_at
FROM checkpoints WHERE work_item_id = :item
ORDER BY created_at DESC LIMIT 1;
```

List the worker pods of the Run's team and compare UIDs:

```sh
kubectl -n ploeg get pods -l app.kubernetes.io/name=ploeg-worker,ploeg.webgrip.dev/team=<team> \
  -o custom-columns=POD:.metadata.name,UID:.metadata.uid,JOB:.metadata.labels.job-name,PHASE:.status.phase,STARTED:.status.startTime
kubectl -n ploeg logs <pod> -c worker --tail=100
```

To follow one Work Item from admission to pull request, search both logs for its id. The controller says when it took the Work Item in, claimed each Run and closed the Shift; the worker says what happened inside a Run. `outcome reported` carries the `failure_reason`:

```sh
kubectl -n ploeg logs deployment/ploeg --since=24h | grep -w 'work_item=<id>'
kubectl -n ploeg logs -l app.kubernetes.io/name=ploeg-worker -c worker --prefix --tail=-1 | grep -w 'work_item=<id>'
```

KEDA keeps the last three finished and the last three failed Jobs of a Role, and workers that found nothing to claim count too, so a worker's log can be gone within minutes. Send container logs to a log store when you want to read them later.

A harness that loops on requests its credential proxies refuse shows it in the worker log. Each refusal is one WARN line, `credential proxy refused a request`, with `proxy` (`forge` or `llm`), `run`, `method`, `path` (without the query string, credentials replaced with `[redacted]`) and `reason`:

| `reason` | The proxy refused |
| --- | --- |
| `missing_placeholder` | A request with no credential (git's first unauthenticated request is a challenge, not a refusal, and is not logged) |
| `wrong_placeholder` | A credential that is not the Run's placeholder, including the real token or key |
| `forbidden_route` | A request to the model gateway that is not inference, such as `/v1/files` or `/anthropic/*`; the list is in the [credential gateway contract](../contracts/credential-gateway.md#route-families) |
| `outside_repository` | A path outside the Run's repository |
| `forbidden_endpoint` | An endpoint or method in the repository that the Run's Role does not need, such as a merge or, on GitLab, a pipeline or a job log. The writer of a fix round gets the failing checks and the end of their logs in its briefing ([the forge's CI](give-runs-a-toolchain-and-checks.md#the-forges-ci)) |
| `unsafe_path` | Dot segments, encoded separators or control characters in the path |
| `not_the_runs_pull_request` | An edit of, or a comment on, a pull request whose head is not the Run's branch in the Run's repository, or an issue |
| `unverified_pull_request` | The same, when the forge gave no usable answer about whose pull request it is; the agent can try again |
| `push_to_other_branch` | A push to any ref other than the Run's branch |
| `branch_deletion` | A push that deletes the Run's branch |
| `drops_a_persons_commits` | A forced push that would remove commits a person pushed to the Run's branch and the base does not hold yet, undo what a person amended in one of its commits while the Run worked, or lose the conflicts a person resolved in a merge. The agent is told which commits and how to keep them, so one line is normal; a Run that repeats it is not reading the answer |
| `repository_hooks` | A push from an OpenHands Run whose diff against the base branch changes `.openhands/hooks.json` or `.openhands` ([ADR-0148](../adrs/0148-every-acp-profile-asks-before-a-mutation-outside-allow-always-and-openhands-refuses-a-repository-that-ships-hooks.md)); the Run ends `stuck` with `repository_hooks` |
| `push_options` | A push with push options (`git push -o`), which a forge acts on as the pusher |
| `uninspectable_push` | A push whose ref update list cannot be read, or whose content the worker could not compare with the forge's branches |
| `uninspectable_body` | A forge API body that is compressed or larger than the proxy inspects, or a GitLab write that is not one JSON document or URL-encoded form with its `Content-Type` |
| `quick_action` | A GitLab write whose text holds a line GitLab would run as a [quick action](https://docs.gitlab.com/user/project/quick_actions/) |
| `credential_in_request` | A forge API request that carries one of the Run's credentials |
| `writes_stopped_by_leak` | A forge write after the Run leaked a credential |
| `harness_finished` | Any forge request after the harness finished, from a verification command or a process the agent left running |

A separate WARN line, `the forge refused the Run's credential behind the proxy`, means the forge answered 401 to the token the worker holds, for example because the Run's push credential was revoked. These lines are only in the worker log; ploegd's audit log does not record them. When the forge refuses the credential while the worker clones, the worker tries again after 5, 15 and 40 seconds, each with a WARN line `the forge refused the Run's credential; cloning again`. After the fourth refusal the Run ends `stuck` with `git clone failed`.

## 4. Apply the fix for what you found

### A live Run that should stop

The worker is alive and renewing, so the sweeper leaves it alone. This happens with a harness that loops without making progress. The harness limits (`PLOEG_HARNESS_TIMEOUT` 100 minutes, idle 15 minutes) and the Job's `activeDeadlineSeconds` (7200) will end it eventually. To end it now, delete its Job:

```sh
kubectl -n ploeg delete job <job>
```

The worker receives SIGTERM and has `terminationGracePeriodSeconds` (90 seconds) to stop the harness, revoke its key and report an outcome. Check that the Run is finished afterwards. If it is still `running` with a future `expires_at`, continue with the next section.

### A Run or Lease whose worker is gone but whose deadline is in the future

Wait for the deadline: at most one `PLOEG_LEASE_TTL` after the last renewal. To act sooner, first confirm with step 3 that no pod for the Run exists: a live worker renews and moves the deadline forward again. Then move the deadline to now and let the sweeper do the rest. **Not implemented yet:** Ploeg has no operator command for this, so you change the deadline in SQL. The change touches only the deadline. The sweeper still records the outcome, drops the Lease, blocks the key and revokes the push credential.

```sql
SET default_transaction_read_only = off;
-- A Shift Run (expires_at is set): writers and readers.
UPDATE agent_runs SET expires_at = now()
WHERE id = :run AND state = 'running' AND expires_at IS NOT NULL;
-- A Lease outside a Shift (a Run from before Shifts, or PLOEG_SHIFTS_UNIFORM=false).
UPDATE leases SET expires_at = now()
WHERE work_item_id = :item AND shift_id IS NULL;
```

Within one sweep interval the logs show `run deadline expired, run reclaimed` or `lease expired, item released`.

### A Run from an operator session

If `operator_run` is true, `ExpireRuns` does not touch the Run and moving its deadline does nothing. Stop or cancel the session in the operator consumer. Ploeg's operator execution reconciliation expires sessions past their own deadline and blocks their keys.

### A pending Run that never starts

Nothing claimed it. Check the workload for its team and Role:

```sh
kubectl -n ploeg get scaledjobs,cronjobs
kubectl -n ploeg describe scaledjob ploeg-worker-<team>-<role>
kubectl -n keda logs deployment/keda-operator --since=30m | grep -i ploeg
```

- **No workload for the Role:** the chart renders one workload per team and Role from `executor.teams[].plan`. A Role that `ploegd` knows but the chart does not render is never claimed. Keep the plan in `executor.teams[].plan` only: `ploegd` reads it there too, and the chart refuses a `config.teams.<name>.plan` with a Role that has no workload.
- **An old worker pod still holds the place:** `ploegd` finished its Run as `lease_lost` and opened a new one, but Kubernetes still counts the old pod. A `cronjob` workload runs one pod at a time and a `keda` workload at most its `maxReplicaCount` (1 by default). A frozen pod keeps the place for up to `executor.activeDeadlineSeconds` (2 hours). A pod on a node that is gone stays `Terminating` until the node returns or leaves the cluster. Look for a pod older than the pending Run with `kubectl -n ploeg get pods -o wide`, and delete it; add `--force` when its node is gone. This is safe: `ploegd` and the forge refuse whatever the old worker still sends.
- **A worker pod that cannot start holds the place too:** a pod in `ImagePullBackOff`, or in `Pending` because no node has room, keeps the image and the size it was made with. Correcting the values therefore helps only the next pod, and there is no next pod while this one waits, for up to `executor.activeDeadlineSeconds` (2 hours). After the repair, delete the Jobs whose pod never started: `kubectl -n ploeg get pods` shows them, and `kubectl -n ploeg delete job <job>` removes one. The next worker starts within the polling interval.
- **Scaler errors:** the KEDA PostgreSQL trigger connects as `executor.scaler.userName` with the `ploeg-scaler` Secret. `kubectl get scaledjobs` shows `READY` as `False`, and `kubectl describe scaledjob` names the cause in a `KEDAScalerFailed` event. Fix the login, its grants, the database name, `sslmode` or the host ([the database login KEDA uses](../../ops/helm/ploeg/README.md#the-database-login-keda-uses)).
- **A Team without a plan under KEDA, with a chart up to 0.2.0-rc.181:** the ScaledJob is ready but stays inactive while its ticket waits, because that chart's query does not count the Run `ploegd` opens for such a Team. Upgrade the chart. Until then, give the Team a plan in `executor.teams[].plan`.
- **Budget exhausted:** `ploegd` logs `claim refused: shift budget exhausted`. The Shift's pool cannot fund another Run, often because unsettled holds are still counted. While settling those holds could refill the pool, the Shift waits. Otherwise the engine parks it at `needs_human` with reason `budget exhausted: pool …`, or with `budget held by unsettled runs: …` after 24 hours of waiting. See [Investigate a Run's spend](investigate-a-runs-spend.md).
- **Workers paused on purpose:** see [Drain workers](drain-workers.md#6-resume).

### A Shift Lease whose Run is not running

The first inconsistency query found a Lease that no sweep removes: `ExpireLeases` skips Shift Leases, and `ExpireRuns` only sees running Runs. The next writer in that Shift cannot take the Lease. **Not implemented yet:** there is no repair command. After confirming no pod for the Run exists, delete the Lease in SQL:

```sql
SET default_transaction_read_only = off;
BEGIN;
DELETE FROM leases l
WHERE l.work_item_id = :item AND l.shift_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM agent_runs r
                  WHERE r.run_token = l.run_token AND r.state = 'running');
INSERT INTO audit_log (actor, action, work_item_id, detail)
VALUES ('operator:<your name>', 'lease.removed_manually', :item,
        '{"reason": "run no longer running"}');
COMMIT;
```

The push credential minted with that Lease is no longer live in the database. The forge orphan sweep, every 15 minutes, revokes it.

### A Work Item left `active` with nothing running

The second inconsistency query found an item that no sweep re-queues. Re-assigning it in the tracker does not help: ingest refreshes an `active` item without re-queuing it. **Not implemented yet:** there is no re-queue command. Re-queue it in SQL:

```sql
SET default_transaction_read_only = off;
BEGIN;
UPDATE work_items SET state = 'queued', next_eligible_at = NULL, updated_at = now()
WHERE id = :item AND state = 'active' AND NOT operator_owned;
INSERT INTO audit_log (actor, action, work_item_id, detail)
VALUES ('operator:<your name>', 'work_item.requeued_manually', :item,
        '{"reason": "active with no lease and no live run"}');
COMMIT;
```

The Shift engine opens a Shift for it on its next pass.

### A Work Item at `stale` or `needs_human`

These are end states, not stuck states. `stale` means the attempt or infrastructure-failure cap was reached ([ADR-0021](../adrs/0021-infra-failures-and-agent-failures-get-separate-retry-budgets.md)); `needs_human` means a Run reported `stuck`, the plan ran out, or the budget did. Read the reason, fix the cause, then re-assign the ticket in the tracker. Re-assignment re-queues the item and resets its attempt counters ([store.go](../../pkg/store/store.go)). Without a tracker, use `POST /api/v1/operator/work-items/{id}/requeue` ([operator API](../contracts/README.md)).

## Verify

1. Both overdue queries from step 2 return nothing.
2. The inconsistency queries return nothing.
3. The item's audit trail shows the transition:

   ```sql
   SELECT at, actor, action, detail FROM audit_log
   WHERE work_item_id = :item ORDER BY at DESC LIMIT 10;
   ```

   Expect `run.expired` or `lease.expired`, then a Shift or queue action.

4. `SELECT state FROM run_llm_accounts a JOIN agent_runs r USING (run_token) WHERE r.id = :run;` moves to `blocked` and later `reconciled`. If it does not, continue with [Investigate a Run's spend](investigate-a-runs-spend.md).

## Symptom, cause, fix

| Symptom | Likely cause | Fix |
| --- | --- | --- |
| Overdue Leases or Runs pile up; logs show `lease sweep failed` or `run sweep failed` | `ploegd` cannot reach or write the database | [Restore after a database outage](restore-after-a-database-outage.md) |
| Overdue rows, no sweep errors, `ploegd` not ready | Controller down or crash-looping | Fix `ploegd`; the sweep catches up on start |
| Run `running` for hours, deadline keeps moving | Worker alive and renewing; harness not progressing | Delete the Job; the worker reports on SIGTERM |
| Run `running`, pod gone, deadline in the future | Pod killed within the last TTL | Wait one TTL, or set `expires_at = now()` |
| Run `running` for hours, `operator_run` true | Operator session; skipped by `ExpireRuns` | Stop or cancel the session in the operator consumer |
| Runs `pending`, no worker pods | No workload for the Role, KEDA scaler error, or workers paused | Align the plan in values, fix scaler credentials, or resume workers |
| Runs `pending`, an older worker pod still there, its Run `lease_lost` | A frozen worker or a lost node still counts as the running worker | Delete the pod, with `--force` when its node is gone |
| Runs `pending`, log `claim refused: shift budget exhausted` | Pool spent or held by unsettled accounts | [Investigate a Run's spend](investigate-a-runs-spend.md) |
| Runs `pending`, log `claim refused: team spend cap reached`, a worker starts every 30 seconds and finds nothing | The Team spent its cap for this period, or holds take the rest of it | Wait for the next period, or raise the cap ([ADR-0162](../adrs/0162-a-team-spends-at-most-its-cap-per-period-and-a-claim-over-it-starts-nothing.md)) |
| Next writer never starts; a Shift Lease exists for a finished Run | Orphan Shift Lease | Delete it in SQL (not implemented as a command yet) |
| Item `active`, nothing running, no live Shift | Orphan item state | Re-queue it in SQL (not implemented as a command yet) |
| Item `stale` or `needs_human` | Retry cap, `stuck` report, plan end or budget | Fix the cause, re-assign in the tracker |
