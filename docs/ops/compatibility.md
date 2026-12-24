---
type: reference
audience: [operator, integrator, contributor]
owner: ploeg
last_verified: 2026-10-26
verified_by: "go test ./internal/compat/ against v0.2.0-rc.47; read pkg/store/store.go (Migrate, applyMigration), pkg/config/config.go (KnownFields), ops/helm/ploeg/values.schema.json, docs/contracts/README.md; go test ./pkg/httpapi/ ./pkg/worker/ (worker version handshake); mise run upgrade-drill from v0.2.0-rc.77 and v0.2.0-rc.1"
---

# Compatibility policy

What Ploeg keeps working from one release to the next, for whom, and for how long. The decision is [ADR 0134](../adrs/0134-ploeg-keeps-each-release-compatible-with-the-one-before-and-removes-only-after-a-deprecated-minor.md). Release mechanics are in [releases](release-versioning.md).

## Versions

Ploeg is `0.x`. Semantic Versioning lets anything change in `0.y.z` ([SemVer 2.0.0 item 4](https://semver.org/spec/v2.0.0.html#spec-item-4)). Ploeg promises more:

| Release | May contain |
| --- | --- |
| Candidate `v0.Y.Z-rc.N` | Additions and fixes. Nothing that breaks the release before it, unless recorded as below. |
| Patch `v0.Y.Z` | Additions and fixes. No break. |
| Minor `v0.Y.0` | Removals of what a previous stable minor deprecated, and recorded breaks. Every break is a `feat!` commit with a `BREAKING CHANGE:` footer, an ADR and a release-notes entry. |

A breaking change raises the minor version, never the major ([ADR 0115](../adrs/0115-candidates-are-calculated-from-conventional-commits-and-a-stable-release-stays-a-reviewed-tag.md)). "The release before it" is the newest `v*` tag reachable from the commit, which is what `go test ./internal/compat/` compares against.

1.0 is a separate decision. When it comes, the deprecation windows below become the 1.x windows in the last column, and a removal from a frozen contract needs a new contract version (`v2` schema file) instead of an exception.

## What is covered

| Surface | Promise | Checked by |
| --- | --- | --- |
| HTTP APIs: run API, worker control, operator API, deploy API, tracker execution, operator delivery (`docs/contracts/*.json`) | v1 is frozen: only optional additions. A consumer ignores unknown fields and treats an unknown enum value as unknown, never as an error. | `go test ./internal/compat/` (schemas against the last release), `go test ./pkg/harness/` (Go types against schemas), `go test ./pkg/httpapi/` (every recorded consumer expectation) |
| Harness contract: Task Spec, Outcome Report, checkpoint | The same v1 rule. | the same |
| MCP tools of `ploeg-mcp` | A tool name is never removed or renamed without deprecation. Tool inputs follow the HTTP rule. | `go test ./internal/compat/` (tool names); inputs by review |
| Database schema (`pkg/store/migrations/`) | Forward-only and append-only. A released migration is never edited, removed or preceded by a new one. Each migration leaves the previous release working on the new schema. | `go test ./internal/compat/` |
| Helm values (`values.yaml`, `values.schema.json`) | A key is removed only after a deprecated stable minor. Its schema follows the HTTP rule. | `go test ./internal/compat/` (schema) |
| Environment variables of `ploegd` and `ploeg-worker` | Removed only after a deprecated stable minor. | `go test ./internal/compat/` (the generated [configuration reference](../reference/configuration.md)) |
| Configuration file keys (`pkg/config`) | Removed only after a deprecated stable minor. The loader refuses unknown keys, so a removal fails boot. | `go test ./internal/compat/` (YAML keys) |
| Contract bundle (`ghcr.io/ploeg-hq/ploeg-contract`) | Layout `schemaVersion` 1 and artifact type `application/vnd.ploeg.contract.v1+json` stay until a bundle v2. Each release's bundle is reproducible byte for byte. | `scripts/test-contract-bundle.sh`, the `contract-bundle-reproducible` job |
| Codes defined only in Go (Shift close reasons, `needs_human` reasons, audit actions) | Treated as enum values: added freely, removed only after deprecation. | review |

Not covered, as in [Prometheus's stability promise](https://prometheus.io/docs/prometheus/latest/stability/): the Go API of packages under `pkg/` and `internal/`, log lines, metric names and labels, the HTML of any page, and tables a dashboard reads through `ploeg_observer`. They change when they must, with a release-notes entry.

## Deprecation

A deprecation is announced in a stable minor and removed no earlier than the next minor. In `0.x` that is at least one stable minor of overlap.

| Surface | 0.x: deprecated element keeps working for | 1.x: for | Modelled on |
| --- | --- | --- | --- |
| HTTP, MCP and harness contracts | one stable minor | removal only in a new contract version | Kubernetes Rule #1 and #4a (GA) |
| Helm values, environment variables, config keys | one stable minor, then one more minor of a refusing error | 6 months or one minor, whichever is longer | Kubernetes Rule #5b (admin-facing CLI) |
| Behaviour (a default, a state name) | one stable minor | 12 months | Kubernetes Rule #7 |

[Kubernetes' deprecation policy](https://kubernetes.io/docs/reference/using-api/deprecation-policy/) sets these windows for its own APIs, flags and behaviour.

A deprecation:

1. marks the element: `"deprecated": true` and a description naming the replacement in the schema, a `DEPRECATED` line in `values.yaml`, or a startup warning for an environment variable or key;
2. keeps the old form working and equal to the new one, as [ADR 0093](../adrs/0093-the-working-state-is-active-and-budget-kept-back-is-a-hold.md) did with `leased` and `active`;
3. is listed in the release notes of the minor that announces it.

The removal is a `feat!` with a `BREAKING CHANGE:` footer and an ADR, and adds an entry to [breaking-changes.yaml](../contracts/breaking-changes.yaml) under the release it breaks against. The entry excuses the break until a release carries the entry, so a candidate cut while the pull request waits asks for no change. After that it is history and excuses nothing new. After a value, variable or key is removed, the chart render or `ploegd` start fails with a message naming the replacement for one more minor, so the error is actionable rather than a silently ignored setting.

## Database

`ploegd` applies the embedded migrations on start, in file-name order, under an advisory lock, each in its own transaction ([`Store.Migrate`](../../pkg/store/store.go)). There are no down migrations.

- **Rolling update.** With the default `RollingUpdate` strategy the new `ploegd` migrates while the old one still serves, and Runs started by the old image keep running. So each migration *expands* only: it adds, and keeps what the previous release reads and writes working. Removing or renaming happens in a later minor's migration, once no supported release uses the old form ([parallel change](https://martinfowler.com/bliki/ParallelChange.html)). Migration 0052's trigger, which rewrites `leased` written by the outgoing release, is the pattern.
- **Rollback.** Running the previous release on the current schema is supported, because every migration expanded. Running an older release than that is not: restore the database from the backup taken before the upgrade ([restore after a database outage](../how-to/restore-after-a-database-outage.md)). Take that backup before every minor upgrade.
- **Skipped versions.** Upgrading across several releases at once is supported: every migration in between runs, in order. Because the old release may not survive a contract step two minors on, [drain the workers](../how-to/drain-workers.md) and scale `ploegd` to zero before an upgrade that skips a minor, then start the new release.
- **Interrupted upgrade.** A migration and its `schema_migrations` row commit in one transaction. A migration cut off by a lock timeout, a killed `ploegd` or a PostgreSQL crash leaves nothing behind, and the next start applies it again. A migration that fails on the data every time cannot be rerun past: restore the backup taken before the upgrade and run the release that took it.

### Locks a migration holds

A migration runs in one transaction, so every lock it takes is held until it commits. `lock_timeout` only bounds the wait to acquire a lock; once held, an `ALTER TABLE` keeps its `ACCESS EXCLUSIVE` lock, which blocks reads and writes of that table, through every statement after it, and a `CREATE INDEX` blocks writes for as long as it builds. On a large table that is an outage of the Shift engine.

- **Add a foreign key `NOT VALID`.** `ALTER TABLE t ADD CONSTRAINT t_x_fkey FOREIGN KEY (x) REFERENCES u (id) NOT VALID` checks only new writes and does not scan `t`. Validate it in a later migration with `ALTER TABLE t VALIDATE CONSTRAINT t_x_fkey`, which takes a `SHARE UPDATE EXCLUSIVE` lock that lets reads and writes go on. Add the column first, without `REFERENCES`, so the column and the constraint are separate statements.
- **Build an index `CONCURRENTLY`.** `CREATE INDEX CONCURRENTLY` lets writes go on while it builds but cannot run inside a transaction. The runner ([`applyMigration`](../../pkg/store/store.go)) wraps every migration in one, so it cannot run such a statement yet. Until it can, keep an index on a large table in a migration of its own, so its write lock is not held behind other work, and say in the release notes how long it blocks writes.
- **Keep each table's `ALTER` short and last.** Put statements that touch a large table after everything that does not, so the exclusive lock is held for the shortest time.

Migration 0090 (Team identity, first in `v0.2.0-rc.117`) predates this guidance. In one transaction it adds `team_id` with a foreign key to `work_items`, `shifts`, `agent_runs`, `leases`, `chats`, `work_item_premise_checks` and `tracker_bindings`, and builds six indexes on them. Those seven tables are locked against reads and writes from the first `ALTER` until the last index is built, which on a large installation can be minutes, during which no Run is claimed and no webhook is stored. It is released and is not changed; plan the upgrade to a release that contains it as a short maintenance window: [drain the workers](../how-to/drain-workers.md), upgrade, and watch the `ploegd` log for `applying migrations`.

| After an upgrade | Recovery | Data lost |
| --- | --- | --- |
| A migration was interrupted | Rerun: restart `ploegd` | None |
| A migration fails on the data every time | Restore the pre-upgrade backup, run the release that took it | Everything after that backup |
| The new release misbehaves, and you came from the previous release | Roll back to it on the upgraded schema | None |
| You need a release older than the previous one | Restore the pre-upgrade backup | Everything after that backup |

The [upgrade drill](../research/2026-10-26-upgrade-drill.md) (`mise run upgrade-drill`) rehearses each row on every change to the store, the run API, the Shift engine or the worker: it restores backups written by the previous release and by `v0.2.0-rc.1`, upgrades them to head, interrupts the upgrade three ways, and rolls back to the previous release. [Recover from a failed upgrade](../how-to/recover-from-a-failed-upgrade.md) has the steps and the measured times. Those times cover PostgreSQL and `ploegd` only. The maintainer's proposed operator target for a CloudNativePG restore with continuous WAL archiving is an RTO of 1 hour and an RPO of 5 minutes; it is not yet measured, and a real restore drill confirms or revises it ([proposed operator target](../how-to/restore-after-a-database-outage.md#proposed-operator-target)).

## Version pairs

| Pair | Supported |
| --- | --- |
| `ploegd` N with `ploeg-worker` N or the previous minor | yes |
| `ploeg-worker` newer than `ploegd` | no; upgrade `ploegd` first, as Kubernetes requires of the kubelet ([version skew policy](https://kubernetes.io/releases/version-skew-policy/)) |
| `ploeg-mcp` and `claude-runner` with `ploegd` | same release; they ship in the same release and the chart pins all images by digest |
| Chart N with images N | same release |
| An operator consumer built against the contract bundle of N or the previous minor, with `ploegd` N | yes; checked for every consumer that records its expectations ([ADR 0147](../adrs/0147-ploeg-serves-the-major-of-each-contract-and-keeps-its-consumers-two-newest-lines-working.md)) |
| Database migrated by N with `ploegd` from the previous release | yes (rollback) |
| Database migrated by N with anything older | no; restore |

Upgrade order: database backup, then `ploegd` (which migrates), then workers (they follow the chart's image), then consumers. A consumer pins Ploeg by version and contract-bundle digest and states the Ploeg version it supports in its own repository.

A consumer asks `GET /api/v1/operator/version` which contract majors this Ploeg serves and refuses to run when one it requires is missing. Ploeg keeps each consumer's two newest release lines working: a consumer records what each line relies on under [docs/contracts/consumers/](../contracts/README.md#contract-versions-and-consumer-expectations), and every pull request runs those expectations. A change that a recorded consumer reads needs a new contract major, served beside the old one for one stable minor.

`ploeg-worker` sends its release as `workerVersion` on `POST /api/v1/claim`. `ploegd` serves a worker of its own minor or the previous one, compared by major and minor only. A worker outside that range gets **426 Upgrade Required** and claims nothing. The body (`workerVersionRefusal` in [run-api.v1.schema.json](../contracts/run-api.v1.schema.json)) names both versions, the oldest and newest worker minor served, and which side to upgrade: `worker` when the worker is too old, `ploegd` when the worker is newer than `ploegd`. The worker logs that at error level and exits without claiming again; the executor's next pod meets the same refusal until the versions are aligned. A claim without `workerVersion`, from a worker released before the handshake, and a version that is not a release (`0.0.0-dev`, a local build) are not judged. Independent of the version, `ploegd` answers **403 `credential_isolation_required`** to a worker that does not send `harness`, `forgeTokenIsolation: proxy` and `llmKeyIsolation: proxy` for a qualified harness ([ADR-0034](../adrs/0034-the-harness-gets-placeholders-the-worker-keeps-credentials.md), amendment of 2026-11-18). A worker released before that amendment sends no `llmKeyIsolation`, so it claims nothing from a `ploegd` that has it, even within the same minor: upgrade the workers with `ploegd` ([upgrade notes](managed-workers.md#credential-isolation-is-required)).

## Recording a break

`go test ./internal/compat/` fails with a message for each break. When a break is decided, add it:

```yaml
exceptions:
  - base: v0.2.0-rc.47
    surface: docs/contracts/operator-api.v1.schema.json
    pointer: /$defs/shift/properties/reservedUsd
    adr: "0093"
```

`base` is the release the break is against, `surface` the file or `config`, `environment`, `mcp` or `pkg/store/migrations`, `pointer` the JSON pointer or name the failure printed (a parent pointer covers everything under it), and `adr` the record that decided it. An entry applies only while its `base` is the newest release, so it never excuses a later break.

In CI the `verify` job fetches tags and sets `PLOEG_COMPAT_REQUIRE_BASE=1`, so a checkout without tags fails instead of skipping. Locally the test skips when no tag is reachable. Set `PLOEG_COMPAT_BASE=v0.x.y` to compare against another release.
