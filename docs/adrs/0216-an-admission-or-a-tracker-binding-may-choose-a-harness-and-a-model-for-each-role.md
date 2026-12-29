---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# An admission or a tracker binding may choose a Harness and a model for each Role

## Context and Problem Statement

An admission names one Harness ([ADR-0098](0098-an-operator-admission-may-choose-each-runs-harness-from-its-teams-allowlist.md)) and one model ([ADR-0103](0103-an-operator-admission-may-choose-each-runs-model-from-the-models-its-roles-policy-lists.md)) for a whole Work Item. Every Role that admits the choice uses it, the others keep their default. A person who wants OpenCode to build and Codex to review cannot ask for that: they get one of the two everywhere, or whatever the installation configured. A tracker binding ([ADR-0186](0186-an-operator-consumer-binds-a-tracker-scope-to-a-team-at-runtime-and-static-routing-wins-on-conflict.md)) names a Harness and no model at all.

On 2026-12-29 the owner asked for this choice per step, for builder, tester and reviewer, with all of them interchangeable, and for the model as a choice of its own beside the Harness. ADR-0098 names "a consumer needs a different Harness per Role in one session" as the reason to look again.

How does a person choose a Harness and a model for each Role of one Work Item?

## Decision Drivers

* A Team still decides which Harnesses and models each Role may use.
* A person who chose something for a Role gets it, or is told why not. They never get another agent without knowing.
* A retry, a later Round and a repair of the same work use the same choice.
* It works for a task from a tracker and for an admission by an Operator Consumer, with and without versions.
* What consumers send today keeps its meaning.

## Considered Options

* **A list of choices, one per Role, beside the choice for the whole Work Item**
* Replace `harness` and `model` by the list
* A stored, named agent that a Work Item refers to by id
* A runtime Team for each combination

## Decision Outcome

Chosen option: "**a list of choices, one per Role, beside the choice for the whole Work Item**", because it needs no new entity, keeps every existing request valid, and is what a stored agent would be resolved to anyway.

1. **The request.** `roles` on `POST /api/v1/operator/work-items` and on a tracker binding lists choices. Each names a Role and a `harness`, a `model` or both. A Role occurs once. The order means nothing, also for the fingerprint of an admission.
2. **The order of precedence.** For its Role a choice goes before the `harness` and `model` of the whole Work Item. The part a choice leaves out follows them, and then the Role's default.
3. **What is allowed.** The rules of ADR-0098 and ADR-0103, applied to the one Role a choice names. A Role outside the Team's plan is refused with 422 `role_not_in_plan`. A Harness or model the Role does not admit is refused as well, also when another Role admits it. That differs from the choice for the whole Work Item, which a Role may answer with its default, because here a person named the Role.
4. **What is stored.** `work_items.role_choices` and `tracker_bindings.role_choices` hold the choices. Each Run still stores the Harness and model it resolved to when its Shift created it, so claims, keys, budgets and records do not change. When a Team's configuration later drops what was chosen, a new Run uses the Role's default, as it does for the whole-item choice, and the Run says so.
5. **What keeps the choice.** Retries, later and re-opened Rounds, a requeue, a repair Follow-Up, and every version ([ADR-0215](0215-each-agent-that-builds-a-task-gets-a-work-item-of-its-own-and-they-are-versions-of-one-task.md)) a binding makes. In versions, a Role with a choice works the same in each, and the other Roles differ by the version's Harness. A tracker task keeps the choices it was admitted with until it is assigned again.
6. **What reads show.** A Work Item, each of its versions and a binding give `roles`. The Teams read gives `roleChoices: true`, which tells a consumer that this Ploeg takes `roles`.

A `prepare_repository` admission takes no `roles`, and neither does a static route. Caps, tools, skills, permissions and instructions stay with the Team's Roles.

### Consequences

* Good, because a person can put any admitted agent on any step, and comparing two reviewers needs no second Team.
* Good, because a choice that cannot be honoured is refused when it is made.
* Good, because a binding can now choose a model, which it could not.
* Bad, because there are two ways to ask for a Harness, one for the whole Work Item and one per Role.
* Bad, because a choice for the writing Role in a binding with `versions` makes every version write with the same agent. The consumer that offers both has to keep them apart.
* Neutral, because a named agent with its own instruction, skills and tools is not decided here. It can resolve to these choices.

### Confirmation

* `go test ./pkg/store/`, `role_choices_test.go`: precedence and the fallback per part, a retry, a waiting Run that keeps its choice when the Team moves to another Harness, versions, a repair, and a new Assignment that replaces the choices.
* `go test ./pkg/httpapi/`, `role_choices_test.go`: admission and binding against the published schema, a replay in another order, a conflict, and each refusal.
* `go test ./internal/ledger/` keeps this record in the index.

## Pros and Cons of the Options

### Replace `harness` and `model` by the list

* Good, because there is one way to ask.
* Bad, because every consumer and every stored binding would have to change, and "this agent wherever it is allowed" is still the most common request.

### A stored, named agent

* Good, because a person sees one thing with a name, and its results can be counted over time.
* Bad, because it is a new entity with its own rights, versions and lifecycle, and it still needs a per-Role choice underneath.

### A runtime Team for each combination

* Good, because Ploeg has runtime Teams already.
* Bad, because the number of Teams multiplies with every combination, and each has its own members, caps and bindings.

## Re-evaluation triggers

* A person wants an agent with a name, an instruction, skills or tools of its own, across Teams.
* A consumer needs another spend cap or time limit for one Role of one Work Item.
* A person wants two agents on one Role in one Round.
* Versions from a tracker need to differ in more than their Harness.

## More Information

* 2026-12-29: the owner asked for the choice per step and for the model beside the Harness. Built on that request; this record waits for the owner's acceptance.
* Answers the first re-evaluation trigger of [ADR-0098](0098-an-operator-admission-may-choose-each-runs-harness-from-its-teams-allowlist.md) and leaves its rules in place.
* Code: [`pkg/work/role_choice.go`](../../pkg/work/role_choice.go), [`pkg/store/role_choices.go`](../../pkg/store/role_choices.go), [`pkg/httpapi/admission_selection.go`](../../pkg/httpapi/admission_selection.go).
