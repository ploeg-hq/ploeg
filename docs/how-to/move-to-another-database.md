---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-12-24
verified_by: "Moved a running installation (chart 0.2.0-rc.181, KEDA 2.21, PostgreSQL 17.6) between two PostgreSQL servers on a kind cluster on 2026-12-24, once with only the Secret changed and once by these steps with a Run in progress"
---

# Move Ploeg to another database

**Symptom:** Ploeg's PostgreSQL moves to another server, for example from a trial instance to CloudNativePG or to a new major version.

**Goal:** `ploegd` and KEDA both read the new database, and the old one takes no more writes.

Two settings name the database, and both must change: the Secret in `database.existingSecret`, which `ploegd` uses, and `executor.scaler`, which KEDA uses to count the waiting work. With only the Secret changed, `ploegd` runs without an error and no worker starts for new work, because KEDA still reads the old database.

Read [Before you start](index.md#before-you-start) for names and the database session. The commands below use `OLD` and `NEW` for connection URIs of a superuser on each server.

## 1. Prepare the new server

Use PostgreSQL 17 or later, no older than the current server. Create the database and its owner. A database dump holds no roles, so create the ones that read Ploeg's tables too, with the passwords they have now:

```sql
CREATE ROLE ploeg_observer NOLOGIN;
CREATE ROLE ploeg_scaler LOGIN;
GRANT ploeg_observer TO ploeg_scaler;
\password ploeg_scaler
```

Leave out `ploeg_scaler` when workers start through a CronJob. [Give dashboards and exporters read access](give-dashboards-read-access.md) lists the other logins.

## 2. Stop `ploegd` and copy the data

Draining first is the quiet way: [Drain workers, steps 1 to 5](drain-workers.md). Without a drain, a Run in progress survives a move that takes less than its Lease, five minutes in the chart. After that its worker stops, and Ploeg starts the Run again.

```sh
kubectl -n ploeg scale deployment/ploeg --replicas=0
kubectl -n ploeg wait --for=delete pod -l app.kubernetes.io/name=ploeg --timeout=2m
pg_dump --no-owner "$OLD" | psql --set ON_ERROR_STOP=1 --single-transaction "$NEW"
```

An error stops the copy and leaves the new database empty. `role "ploeg_observer" does not exist` means that step 1 was skipped.

Then close the old database. Whatever still uses it now fails visibly, instead of reading old work:

```sql
ALTER DATABASE app ALLOW_CONNECTIONS false;
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'app';
```

## 3. Point Ploeg at the new database

1. Put the new connection URI in the Secret that `database.existingSecret` names.
2. Set `executor.scaler.host`, and `port`, `dbName` and `sslmode` where they differ.
3. Upgrade the release with `helm upgrade --wait`. That starts `ploegd` again, which reads the Secret only when it starts. The upgrade fails when KEDA cannot sign in to the new database.
4. After a drain, [resume the workers](drain-workers.md#6-resume).

## Verify

1. `kubectl -n ploeg get scaledjobs` shows `READY` as `True` for every workload.
2. The log of `ploegd` says `ploeg_observer grants applied`.
3. Both databases hold as many Work Items, Runs and audit records as before the move:

   ```sql
   SELECT (SELECT count(*) FROM work_items) AS work_items,
          (SELECT count(*) FROM agent_runs) AS runs,
          (SELECT count(*) FROM audit_log) AS audit;
   ```

4. A newly assigned ticket reaches `running`.

To go back before new work has run, open the old database again with `ALLOW_CONNECTIONS true` and restore both settings. Once Runs have worked on the new database, going back loses them.

## Symptom, cause, fix

| Symptom | Likely cause | Fix |
| --- | --- | --- |
| Tickets wait and no worker starts, and `ploegd` logs no error | `executor.scaler` still names the old database | Set it as in step 3 |
| `READY` is `False`, with `password authentication failed for user "ploeg_scaler"` | The login is missing on the new server, or has another password than the `ploeg-scaler` Secret | Create it as in step 1, or set its password again |
| `permission denied for table agent_runs` | `ploeg_observer` came after the copy, so the grants are missing | Restart `ploegd`, which grants them at start |
| `ploegd` still writes to the old database | It started before the Secret changed | Restart it |
