---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: 0135
review-by: 2027-03-31
---

# Each agent that builds a task gets a Work Item of its own, and they are versions of one task

## Context and Problem Statement

A person wants several agents to build the same task, and to see which one did it best. On 2026-12-29 the owner asked for this on a project in the Unfold application: tick several agents, and every task of that project is built by each of them.

Ploeg cannot do that today. A tracker task is one Work Item, because `(provider, external_id)` is unique. A Work Item has one Harness ([ADR-0098](0098-an-operator-admission-may-choose-each-runs-harness-from-its-teams-allowlist.md)), one Lease, so one writer at a time, one branch and one pull request. Admitting the task twice by hand works for operator work only, and Ploeg then does not know that the two belong together: it tells each agent that the other is working on the same files, and after one is merged the other stays open.

[ADR-0135](0135-a-bake-off-runs-one-work-item-on-several-configurations-and-a-shadow-judge-recommends-while-a-person-picks.md) proposed a bake-off for this in October: one Shift with parallel first attempts, a judge, and a person who picks one attempt that then continues. It waited for a consumer to ask, and nothing of it was built. The request that came differs from it in three ways. It is about tracker tasks too, which ADR-0135 excluded. People compare whole pull requests, with their pipeline, review and fix rounds, not first attempts. Nobody asked for a judge.

How do several agents build one task, so that a person can compare what each delivered?

## Decision Drivers

* A person judges what they would merge: a pull request whose pipeline ran and whose review is done.
* One Lease per Work Item stays the rule. It is what keeps two writers off one branch.
* It works for a task from a tracker and for an admission by an Operator Consumer.
* The cost is known before it is spent: several agents cost several times as much.
* Nobody has to clean up after choosing.
* The smallest change that does it.

## Considered Options

* **Each agent gets a Work Item of its own, linked as versions of one task**
* A bake-off Shift with parallel attempts and a judge (ADR-0135)
* Several writing Runs in one Work Item, each with its own branch
* The consumer admits the task once per agent and keeps the link itself

## Decision Outcome

Chosen option: "**each agent gets a Work Item of its own, linked as versions of one task**". Everything after admission then exists already: Shift, Rounds, Lease, budget, branch, CI gate, review, Follow-Ups, delivery facts. Only the link and what follows from it are new.

1. **The link.** `work_items.version_of` names the first version of the task. The first version, and work with one version, has none. Versions share the Team, the repository and the base branch. A task has at most six versions.
2. **From a tracker.** A tracker binding ([ADR-0186](0186-an-operator-consumer-binds-a-tracker-scope-to-a-team-at-runtime-and-static-routing-wins-on-conflict.md)) names further Harnesses in `versions`, beside the one in `harness`. An Assignment then makes the Work Item of the task, with the binding's `harness`, and one version for each Harness in `versions`. Only the first is tied to the tracker task; the others exist only in Ploeg. A new Assignment of the task queues them again under the rule of the first. An edit of the task reaches all of them.
3. **From an Operator Consumer.** `POST /api/v1/operator/work-items` takes `versionOf`, the id of any version of the task. Each version is an Admission of its own, with its own `requestId`, Harness, model and `budgetUsd`, so a person agrees to an amount per version.
4. **The start.** The first version passes the checks before a Shift: open dependencies and the premise check ([ADR-0123](0123-dispatch-waits-for-tracker-dependencies-and-an-opt-in-free-premise-check.md)). The others wait until it did, so a person gets one question and not one for each agent. After that every version runs by itself, under the Team's `maxRunning` and spend cap.
5. **No version knows of another.** A Run's briefing leaves the other versions out of the active work it lists, because an agent that reads another's branch no longer shows what it can do.
6. **The tracker task** hears of every version with the name of its agent. A version that stopped does not move the task, because another may still finish it.
7. **The choice is the merge.** Once a person merges the pull request of one version, Ploeg withdraws the others with reason `another_version_merged`, stops their Runs, and closes their pull requests with a comment that names the merged one. Their branches stay. A version a person queues again after the merge goes on.
8. **The task taken back.** When the tracker task is closed or taken back from Ploeg, every version is withdrawn. Their pull requests stay open, because nobody chose between them.
9. **The facts.** Operator reads give a Work Item its `harness` and `versionOf`, and its detail lists all `versions`. Cost, Rounds, duration, checks and pull request are read per Work Item, as before. Ploeg ranks nothing. The Teams read gives `maxVersions`, which also tells a consumer that this Ploeg knows versions.

There is no judge and no reservation over all versions together. A consumer that wants either can add it: the total is the sum of what it admits, and a Team's spend cap ([ADR-0162](0162-a-team-spends-at-most-its-cap-per-period-and-a-claim-over-it-starts-nothing.md)) bounds the tracker path.

### Consequences

* Good, because every version ends as a pull request with its own pipeline and review, which is what a person decides on.
* Good, because a version uses the code every Work Item uses, and one that fails or stops does not touch the others.
* Good, because it works the same for a tracker task and for an admission.
* Bad, because cost is multiplied, on the tracker path for every task of a binding with `versions`. A binding names them explicitly, a consumer shows the number, and the Team's cap holds.
* Bad, because the losing versions also paid for review and fix rounds. ADR-0135 would have stopped them after the first attempt.
* Bad, because versions take `maxRunning` places from other work of the Team.
* Neutral, because an agent works on the Roles that admit its Harness. The other Roles keep their own, so a comparison compares those Roles.

### Confirmation

* `go test ./pkg/store/`, `versions_test.go`: one Work Item per Harness, each with its own branch; a repeated Assignment makes none; a new Assignment queues them again; an edit reaches them; the limit, the Team and the repository are held; a merge supersedes the others and a version queued again after it is left alone; versions are not each other's active work.
* `go test ./pkg/shiftengine/`, `versions_test.go`: a version gets no Shift before the first; the tracker task hears of each by its agent; a stopped one leaves the status alone; the others are withdrawn before a merge closes the task; a superseded pull request is closed and names the merged one.
* `go test ./pkg/httpapi/`, `versions_test.go`: the binding and admission routes and their refusals against the published schema, and the withdrawal after a merge and after an unassignment.
* `go test ./internal/ledger/` keeps this record in the index.

## Pros and Cons of the Options

### A bake-off Shift with parallel attempts and a judge

* Good, because the whole comparison is one reserved amount, and only the chosen attempt pays for review and fix rounds.
* Bad, because a person picks before any pipeline or review ran, on a diff and a judge's note.
* Bad, because it needs parallel writers in one Work Item, so a new rule beside the Lease, a new state, a choose route and a judge Role.

### Several writing Runs in one Work Item

* Good, because the tracker task keeps one Work Item.
* Bad, because the Lease, the branch, the review loop, the CI gate and the delivery facts all assume one line of work per Work Item.

### The consumer keeps the link itself

* Good, because Ploeg does not change for admitted work.
* Bad, because a tracker task still becomes one Work Item.
* Bad, because Ploeg tells the agents about each other, and leaves the other pull requests open after a merge.

## Re-evaluation triggers

* Ten tasks were built in several versions and a person merged one of them. Look at what the others cost after their first Round: if that is more than a third of the total, stopping earlier is worth building.
* A person asks for a recommendation between versions, or for one amount over all of them.
* A task needs versions that differ in model, skills or instructions and not in Harness, from a tracker.
* A person merges two versions of one task on purpose.

## More Information

* 2026-12-29: the owner asked for several agents on one project. Built on that request; this record waits for the owner's acceptance.
* Supersedes [ADR-0135](0135-a-bake-off-runs-one-work-item-on-several-configurations-and-a-shadow-judge-recommends-while-a-person-picks.md), which was proposed and never built.
* Code: [`pkg/store/versions.go`](../../pkg/store/versions.go), [`pkg/shiftengine/versions.go`](../../pkg/shiftengine/versions.go), [`pkg/httpapi/versions.go`](../../pkg/httpapi/versions.go).
