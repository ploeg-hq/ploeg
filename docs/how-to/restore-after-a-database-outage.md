---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-10-26
verified_by: "Ran the restore drill (mise run restore-drill) locally and on the CI runner, and the upgrade drill (mise run upgrade-drill) locally and on the CI runner; read apps/ploeg cmd/ploegd/{main,sweep}.go (startup ping retry, Migrate, boot orphan sweeps), pkg/store/store.go (Migrate, ExpireLeases), pkg/store/shift.go (ExpireRuns), pkg/httpapi/server.go (readyz), pkg/worker/worker.go (renewLoop), ops/helm/ploeg and docs/operations/first-cutover.md"
---

# Restore Ploeg after a database outage

**Symptom:** `ploegd` reports `db unreachable` on `/readyz`, crash-loops with `database unreachable after retries`, or logs `lease sweep failed`; workers log `lease renewal failed`. Or the database was restored from a backup.

**Goal:** bring `ploegd` back on a healthy database, let the sweeper clean up the Runs the outage killed, and, after a restore from backup, find the work and spend that the restored database no longer knows about.

Read [Before you start](index.md#before-you-start) for names and the database session.

## What an outage does

All of Ploeg's state is in PostgreSQL. When it is unreachable:

- `/readyz` returns 503, so the Service stops routing tracker webhooks and worker requests to `ploegd`. `/healthz` stays 200, so Kubernetes does not restart the pod ([server.go](../../pkg/httpapi/server.go)).
- The sweeper logs errors and does nothing.
- Each worker fails to renew. After three failed renewals, about one `PLOEG_LEASE_TTL` (5 minutes in the chart), it cancels its Run to avoid a double claim. It cannot report the outcome while the database is down.
- A starting `ploegd` listens at once and answers `/healthz`, while `/readyz` answers 503 `not ready: waiting for the database`. It pings the database for two minutes, then exits. Kubernetes restarts it with backoff until the database answers ([main.go](../../cmd/ploegd/main.go)). During a rollout the old pod keeps serving until the new one is ready.
- The KEDA scaler cannot read the queue, so no new worker pods start.

After the database returns, `ploegd` applies any missing migrations at start (tracked in `schema_migrations`). Its sweeper then finishes every Run whose deadline passed during the outage as `failed` with `lease_lost`, and blocks its key. The Shift engine re-opens a failed writer's Round, within the retry cap.

## 1. Stop new dispatch

Pause the worker workloads as in [Drain workers, steps 1 and 2](drain-workers.md#2-stop-new-claims). A pod that starts while `ploegd` does not answer asks again for a minute, and then its Job fails. Pausing keeps the recovery quiet, so the sweeper can finish the Runs the outage killed before new ones start.

## 2. Bring the database back

The database is a CloudNativePG cluster that the GitOps repository defines. Its recovery procedure, including restore from backup, belongs to the platform, not to Ploeg. Check its state:

```sh
kubectl -n ploeg get clusters.postgresql.cnpg.io ploeg-db
kubectl -n ploeg get pods -l cnpg.io/cluster=ploeg-db
```

Before you continue, decide which case you are in:

- **Outage:** the same data came back, for example after a failover or a node restart. Skip step 5.
- **Restore from backup:** the database now reflects an earlier point in time. Everything Ploeg recorded after that point is gone. Do step 5.

Do not run an older `ploegd` image against a database that a newer one has migrated. Migrations run forward only. The one exception is the release directly before it ([compatibility](../ops/compatibility.md#database)). A backup taken by an older release may go the other way: the current `ploegd` migrates it forward on start, which the [upgrade drill](../research/2026-10-26-upgrade-drill.md) rehearses. When the restore follows a failed upgrade, use [Recover from a failed upgrade](recover-from-a-failed-upgrade.md).

## 3. Bring `ploegd` back

If `ploegd` gave up while the database was down, restart it rather than wait for the crash-loop backoff:

```sh
kubectl -n ploeg rollout restart deployment/ploeg
kubectl -n ploeg rollout status deployment/ploeg --timeout=180s
kubectl -n ploeg logs deployment/ploeg --since=10m \
  | grep -E 'database not ready|migration|orphan sweep|sweep failed'
```

A `migration <name>: …` error stops `ploegd` at start. Do not edit `schema_migrations` to get past it. Find out why the migration fails on this database.

## 4. Let the sweeper clean up

Within one sweep interval, Runs that died during the outage finish. Watch them:

```sql
SELECT count(*) FILTER (WHERE state = 'running' AND expires_at < now()) AS overdue_runs,
       count(*) FILTER (WHERE state = 'running') AS running_runs
FROM agent_runs;
SELECT count(*) AS overdue_leases FROM leases WHERE expires_at < now();
SELECT action, count(*) FROM audit_log
WHERE at > now() - interval '30 minutes' AND action IN ('run.expired', 'lease.expired', 'infra_cap')
GROUP BY action;
```

`infra_cap` means a Work Item outside a Shift reached its infrastructure-failure cap and went `stale`. The outage caused that, not the agent. Re-assign those tickets in the tracker once Ploeg is healthy.

Then check that the killed Runs' inference accounts settle. Give the settlement sweep its quiet period (15 minutes by default) before you worry:

```sql
SELECT a.state, count(*) FROM run_llm_accounts a JOIN agent_runs r USING (run_token)
WHERE r.state = 'finished' AND a.state <> 'reconciled'
GROUP BY a.state;
```

[Investigate a Run's spend](investigate-a-runs-spend.md) covers accounts that stay unsettled.

## 5. After a restore from backup: find what was lost

The restored database is missing everything after the backup point. The gateway and the forge still hold what happened in that gap. Ploeg has no tool to compare the two. **Not implemented yet:** a post-restore reconciliation command. Work through the gap by hand:

1. **Keys minted in the gap.** `ploegd` runs an orphan sweep once it is ready after a start, and every 15 minutes. It ends the gateway keys and per-Run forge tokens of the Runs the restored database holds and knows to have ended. A Run claimed in the gap is not in that database, so its credentials stay: they could as well belong to another installation on the same gateway or forge user. Its worker stops at its next renewal. A gateway key then ends after `executor.litellm.keyDuration` (4 hours by default), a GitHub token within an hour and a GitLab token on its expiry date. A Forgejo token has no expiry: sign in as the bot user and delete the `ploeg-run-*` tokens created after the backup time. To end a gateway key sooner, block the `ploeg-*` keys LiteLLM made after the backup time.
2. **Spend in the gap.** Blocking a key does not account for its spend. In the LiteLLM logs, find spend from `ploeg-*` aliases after the backup time whose alias is not in the database:

   ```sql
   SELECT alias FROM run_llm_accounts;
   ```

   That spend belongs to no Shift, and Ploeg cannot record it. **Not implemented yet:** importing it. Record it with its evidence in the operational record.
3. **Assignments in the gap.** At its first start on the restored database `ploegd` compares the assigned open items of each routed Scope with the list in the backup and [hands over every item assigned since](../ops/board.md#assignments-whose-webhook-was-lost), also one that was already finished in the gap. Such a Work Item runs again on its own branch and updates the pull request it had. To avoid paying for it twice, unassign the items whose pull request is good before you start `ploegd`. A tracker adapter that cannot list its assigned items needs them assigned again by hand; compare the tracker with `SELECT provider, external_id, state FROM work_items WHERE updated_at > '<backup time>';`.
4. **Branches and pull requests from the gap.** A writer that ran in the gap may have pushed an `agent/<tracker>-<ticket id>` branch or opened a pull request that Ploeg no longer knows about. Review them on the forge before you resume dispatch, and close or delete what a new Run must not build on.

## 6. Resume dispatch

Unpause the workers and resume the HelmRelease as in [Drain workers, step 6](drain-workers.md#6-resume).

## Verify

1. `/readyz` answers 200:

   ```sh
   kubectl -n ploeg port-forward svc/ploeg 8080:8080
   # in a second shell
   curl -s -o /dev/null -w '%{http_code}\n' http://localhost:8080/readyz
   ```

2. The overdue counts in step 4 are 0, and the `ploegd` log shows no `sweep failed` for 15 minutes.
3. A newly assigned ticket reaches a worker pod and its Run reaches `running`.

## What a restore can promise

The [restore drill](../research/2026-10-25-restore-drill.md) rehearses this procedure on every pull request and merge queue entry, and weekly:

```sh
mise run restore-drill
```

It takes a hot base backup of a running database (`pg_backup_start`, a copy of the data directory, `pg_backup_stop`, the WAL written meanwhile), keeps writing, destroys the database and restores the backup into a clean data directory. A fresh `ploegd` then holds exactly the backup point's Work Items, Runs, Leases, LLM accounts, Shift spend, checkpoints and audit log. Every token from before the restore is refused: a Run whose deadline passed during the outage, a Run minted after the backup point, and a second report from a Run that had already settled. A Run whose deadline had not passed yet is still its worker's until that deadline: if the restore takes less than one `PLOEG_LEASE_TTL`, a worker that kept running may renew it, as it could after a plain outage. The sweeper finishes the in-flight Run as `lease_lost`, each item returns to `queued` or keeps `needs_human`, and a new claim gets a new token.

Measured on 2026-10-25, embedded PostgreSQL 18 with a 59 MB data directory, single node:

| Where | RTO, destruction to `ploegd` serving | of which PostgreSQL recovery | RPO, backup point to destruction |
| --- | --- | --- | --- |
| CI runner (`ubuntu-24.04`), two runs | 297 ms, 301 ms | 122 ms, 123 ms | 236 ms, 227 ms |
| A 32-thread workstation, five runs | 0.67–1.39 s | 0.55–1.24 s | 0.21–0.31 s |

The RPO is exactly the backup point: every write before it came back and every write after it, a settled 0.75 USD included, was gone. The drill's window is short only because the drill destroys the database a fraction of a second after the backup.

The [upgrade drill](../research/2026-10-26-upgrade-drill.md) does the same with a backup written by an older release's own code, 13,037 rows in a 77 MB data directory, and migrates it to the current release before `ploegd` starts. From `v0.2.0-rc.77` it served again in 287 ms on the CI runner and 0.60 to 0.67 s on a workstation, and from `v0.2.0-rc.1`, 39 migrations included, in 424 ms and 0.77 to 1.03 s. A worker of the older release that kept running got `gone` on its next renewal and could not checkpoint or report.

These numbers time the database and `ploegd`, not a production restore. A CloudNativePG restore also downloads the base backup and replays archived WAL from object storage, both of which grow with the database and the time since the last base backup, and the pod has to be scheduled and its volume bound. With continuous WAL archiving the RPO is the archiving delay, not the age of the base backup.

### Proposed operator target

The maintainer proposed this target on 2026-10-27. It is a target, not a measurement: no CloudNativePG restore of `ploeg-db` has been timed yet, and the target is confirmed or revised by the first real restore drill ([#22](https://github.com/ploeg-hq/ploeg/issues/22)).

| Scope | RTO, outage to `ploegd` serving | RPO, data lost | Status |
| --- | --- | --- | --- |
| PostgreSQL restored by CloudNativePG from object storage, with continuous WAL archiving | 1 hour | 5 minutes | Proposed, not yet measured |

The 5-minute RPO assumes WAL segments reach object storage at least every 5 minutes, which CloudNativePG's default `archive_timeout` of `5min` gives. The 1-hour RTO covers scheduling the pod, binding its volume, downloading the base backup and replaying WAL, which the drills above leave out. Until a drill records a CloudNativePG restore within both numbers, do not present them as measured.

## Symptom, cause, fix

| Symptom | Likely cause | Fix |
| --- | --- | --- |
| `ploegd` crash-loops with `database unreachable after retries` | Database still down or its Service not resolving | Recover the CloudNativePG cluster; then restart `ploegd` |
| `ploegd` exits with `cannot execute CREATE TABLE in a read-only transaction` | The restored database is still in recovery and accepts only reads | Wait until `SELECT pg_is_in_recovery()` answers `false`, or point `ploegd` at the cluster's read-write Service, which follows the promoted primary |
| `ploegd` exits with `migration <name>: …` | The schema on the restored database conflicts with a migration | Investigate that migration against the data; never edit `schema_migrations` |
| Pod running, not ready, `/readyz` says `not ready: waiting for the database` or `applying migrations` | `ploegd` is still starting against a slow or unreachable database | Wait up to two minutes; then see the first row |
| New work is refused with 503 while `/readyz` may still answer 200; the log says `No space left on device` | The volume of the database is full. PostgreSQL first refuses only what needs new space, and later new connections too | Grow the volume, or free space on it. `ploegd` needs no restart: Runs in progress usually finish, and a ticket assigned meanwhile is picked up at the next ten-minute check |
| Pod running, not ready, `/readyz` says `db unreachable` | Connection string or credentials in `ploeg-db-app` no longer valid | Check the Secret the cluster generated; restart `ploegd` after it changes |
| Many `run.expired` and `lease.expired` rows after recovery | Runs cancelled themselves during the outage | Expected; the Shift engine retries writers within the cap |
| Items `stale` with `infra_cap` after recovery | The outage used up the infrastructure-failure budget | Re-assign the tickets in the tracker |
| Accounts stuck `unknown` after recovery | The gateway cannot report keys that were deleted in the meantime | [Investigate a Run's spend](investigate-a-runs-spend.md) |
| Tickets assigned during the outage never ran | Webhooks were refused while `ploegd` was unready | Re-assign them |
| An agent branch or pull request exists that Ploeg does not know | A Run in the restored-away gap pushed it | Review or close it before re-assigning |
