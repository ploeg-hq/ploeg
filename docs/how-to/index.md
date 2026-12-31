---
type: landing
audience: [operator]
owner: ploeg
last_verified: 2026-09-23
verified_by: "Read ops/helm/ploeg/{values.yaml,templates/*}, pkg/store/migrations/0001-0016 and cmd/ploegd/{main,sweep}.go"
---

# Operate Ploeg: runbooks

These runbooks cover the recurring operator tasks for a cluster deployment of Ploeg. Each one starts from a symptom, gives the commands, says how to verify the result and ends with a symptom → cause → fix table.

| Runbook | Use it when |
| --- | --- |
| [Recover a stuck Lease or Run](recover-a-stuck-lease-or-run.md) | A Work Item stays `active` (before ADR-0093, `leased`), a Run stays `running` or `pending`, or a new writer cannot start |
| [Rotate credentials](rotate-credentials.md) | You replace the LiteLLM master key, a forge token, a worker bootstrap token or the worker signing key |
| [Drain workers before maintenance](drain-workers.md) | You need a quiet Ploeg before an upgrade, a gateway change or database work |
| [Investigate a Run's spend](investigate-a-runs-spend.md) | A Shift's budget looks wrong, a hold is not released, or you need to prove what a Run cost |
| [Restore after a database outage](restore-after-a-database-outage.md) | PostgreSQL was unavailable or was restored from a backup |
| [Move Ploeg to another database](move-to-another-database.md) | PostgreSQL moves to another server, or tickets wait without a worker after it did |
| [Move the forge to another address](move-the-forge-to-another-address.md) | Forgejo or GitLab gets another host name, port or protocol, or links to older pull requests are dead after it did |
| [Use a forge with a private certificate authority](use-a-forge-with-a-private-certificate-authority.md) | `ploegd` stops with `x509: certificate signed by unknown authority` |
| [Recover from a failed upgrade](recover-from-a-failed-upgrade.md) | `ploegd` stops on a migration after an upgrade, the new release misbehaves, or you must decide between rolling back and restoring |
| [Give Runs a toolchain and checks](give-runs-a-toolchain-and-checks.md) | Agents open pull requests that fail checks they could not run in the sandbox |
| [Let pull requests fit beside each other](let-pull-requests-fit-beside-each-other.md) | Several agents change the same files at once, and the second pull request conflicts once the first is merged |
| [Show the change before a person reviews it](show-a-change-before-review.md) | A person should get a short film of the change, with a result per acceptance criterion, when Ploeg asks for a review |
| [Route a board that serves several repositories](route-a-multi-repo-board.md) | One board holds tickets for more than one repository, or a ticket was refused with a `repo/*` label reason |
| [Send deploys from a pipeline to Ploeg](send-deploys-from-a-pipeline.md) | An operator consumer should see where a merged change is live |
| [Map tracker statuses to delivery gates](map-tracker-statuses-to-gates.md) | An operator consumer should see every board status, the gate a ticket stands in, and bounces with a reason |
| [Connect GitHub Issues as a work source](connect-github-issues.md) | Issues in GitHub repositories should become Work Items, or a labelled issue did not dispatch |
| [Connect GitHub as a forge](connect-github-as-a-forge.md) | Runs should open pull requests on GitHub, or a GitHub push, webhook or token mint fails |
| [Let operators connect trackers and forges](let-operators-connect-trackers-and-forges.md) | A consumer should connect ClickUp, GitLab, Forgejo or a GitHub App for a person, with no secret on anyone's clipboard |
| [Qualify ClickUp with GitLab](qualify-clickup-with-gitlab.md) | You want proof that a ticket in a real ClickUp List becomes a merge request in a real GitLab project, before relying on the pair |
| [Register Work Targets at runtime](register-work-targets-at-runtime.md) | A consumer should make a repository a Work Target for a person, after its forge connection was granted it, without a configuration change |
| [Configure a connection secret store](configure-a-connection-secret-store.md) | Operator consumers should make tracker or forge connections, so Ploeg needs an OpenBao, Vault or Kubernetes Secret store for their secrets |
| [Ask Ploeg from an AI client over MCP](ask-ploeg-from-an-ai-client.md) | A person wants to ask Claude Code, Codex or Cursor what waits for them, why, and what it cost |
| [Serve Ploeg's MCP tools over HTTPS with a browser sign-in](serve-ploeg-mcp-over-https.md) | People should reach Ploeg's MCP tools from Claude Code, VS Code or Cursor through one URL and their identity provider, without a local binary or token |
| [Read pull requests others open](read-pull-requests-others-open.md) | A dependency bot, a designer or a client opens pull requests and the people who merge them want a Team's report on each one, on the pull request |
| [Do a Work Item yourself](do-a-work-item-yourself.md) | A person does a task without an agent and wants it on the same Work Item, with a review and a film of their own pull request |
| [Run Claude Code in the claude-runner](run-claude-code-in-the-claude-runner.md) | You upgrade from a release whose claude-runner image shipped Claude Code, a runner or `claude-environment` worker fails with a `ploeg-install-claude-code:` message, or you need another Claude Code version or no download at start |
| [Let people run a task on their own computer](let-people-do-a-task-on-their-own-computer.md) | People want an agent to work on their own computer, where they can follow and steer it, with no more reach than it has on the cluster |
| [See how agents do in Grafana](see-how-agents-do-in-grafana.md) | You want to know which agent and version runs, what goes wrong in its tool calls, where its time goes, or which skills it opens |
| [Give dashboards and exporters read access](give-dashboards-read-access.md) | Grafana, a metrics exporter or the KEDA scaler reads the database with `pg_read_all_data`, or a reader gets `permission denied` |

For accounts whose final cost is uncertain, [Reconcile uncertainty](../ops/managed-workers.md#reconcile-uncertainty) sets the rules these runbooks follow.

## Before you start

The commands assume the names the current GitOps layout gives the [Helm chart](../../ops/helm/ploeg/README.md)'s release, database and gateway; the chart itself names no database or gateway. If your deployment differs, substitute the names:

| Thing | Default name |
| --- | --- |
| Namespace | `ploeg` |
| Controller Deployment, Service and HelmRelease | `ploeg` (the Helm release name) |
| Worker workloads (ScaledJob or CronJob) | `ploeg-worker-<team>` or `ploeg-worker-<team>-<role>` |
| Worker pods | label `app.kubernetes.io/name=ploeg-worker`, plus `ploeg.webgrip.dev/team` and `ploeg.webgrip.dev/role` |
| PostgreSQL cluster (CloudNativePG) | `ploeg-db`, database `app` |
| LiteLLM gateway | Service `litellm` in namespace `ai`, port 4000 |

Terms used throughout: a **Work Item** is one unit of work from a tracker. A **Shift** is one Team's engagement with it, holding the budget pool. A **Run** is one Role working once, as one worker pod. A **Lease** is the exclusive right to write the Shift's branch; only writing Runs hold one. The **sweeper** is the loop in `ploegd` ([sweep.go](../../cmd/ploegd/sweep.go)) that expires overdue Leases and Runs, blocks their gateway keys and settles spend. The [glossary](../domain/glossary.md) defines each term.

Desired state lives in Git and Flux reconciles it. The runbooks use `kubectl` for observation and for short, deliberate interventions. When a step needs a lasting change, make it in the GitOps repository.

### Open a database session

Ploeg has no operator CLI. Read its state through the [operator API](../contracts/README.md) or [ploeg-mcp](ask-ploeg-from-an-ai-client.md) where a runbook shows how: [Investigate a Run's spend](investigate-a-runs-spend.md) needs no database session. The runbooks that still inspect state directly use `psql` on the primary database pod:

```sh
PRIMARY=$(kubectl -n ploeg get pods \
  -l cnpg.io/cluster=ploeg-db,cnpg.io/instanceRole=primary -o name)
kubectl -n ploeg exec -it "$PRIMARY" -c postgres -- psql -d app
```

Older CloudNativePG versions label the primary `role=primary` instead of `cnpg.io/instanceRole=primary`.

Start every investigation read-only, so a mistyped statement cannot change state:

```sql
SET default_transaction_read_only = on;
```

Leave read-only mode only for a write that a runbook names, and run that write in its own transaction. The queries select `left(run_token, 12)`, never the full token: the full run token is a credential. The first 12 characters are the suffix of the Run's LiteLLM key alias `ploeg-<12 hex>`.
