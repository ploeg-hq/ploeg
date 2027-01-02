---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-06-30
---

# Compared Work Items are not told about each other

## Context and Problem Statement

A consumer can compare two Harnesses on the same task by admitting the task once per Harness ([ADR-0098](0098-an-operator-admission-may-choose-each-runs-harness-from-its-teams-allowlist.md)). Every Run is briefed with the other active Shifts in its repository: their titles, branches and paths ([ADR-0123](0123-dispatch-waits-for-tracker-dependencies-and-an-opt-in-free-premise-check.md)). That is right for different tasks and wrong for versions of one task, because each version then reads where the others work and may copy them or stop as a duplicate. [ADR-0135](0135-a-bake-off-runs-one-work-item-on-several-configurations-and-a-shadow-judge-recommends-while-a-person-picks.md) proposes a Shift that runs every version itself, which is not built and leaves out work that starts in a tracker. How does a consumer compare versions today without the versions influencing each other?

## Decision Drivers

* A version must not learn from Ploeg what another version is doing.
* Work that is not part of the comparison is still told about every version, so real collisions stay visible.
* The first version may be a tracker's Work Item, which exists before anyone compares it.
* A consumer cannot use the field to hide unrelated work or to learn about a Work Item it may not read.

## Considered Options

* An Admission names the Work Item it is another version of, and Ploeg leaves the versions out of each other's active work
* Build ADR-0135 first
* Compare in separate copies of the repository, or one version after the other
* A switch per Team that turns the active work section off

## Decision Outcome

Chosen option: "An Admission names the Work Item it is another version of", because it is the smallest change that keeps versions apart and works when the first one came from a tracker.

* `POST /api/v1/operator/work-items` takes an optional `comparedWith`: the id of a change Work Item of the same Team, on the same repository and base branch. Anything else is refused with `422 comparison_refused`, whether the Work Item is missing or only different, and nothing is recorded.
* Every version is stored against the first one, whichever version the Admission named.
* The versions are left out of each other's active work. Everything else about them is unchanged: each has its own Shift, budget, branch and pull request.
* The field is part of the fingerprint and of the audit event.

### Consequences

* Good, because a comparison can start from a tracker's task and still be fair.
* Good, because each version gets the forge's own CI on its own pull request.
* Bad, because one task gives as many pull requests as it has versions, and a person closes the ones they do not want.
* Bad, because the budget is reserved per version and not for the comparison as a whole. ADR-0135 would do that.
* Bad, because a version can still see another one's branch when it fetches the repository. Ploeg does not point it there.

### Confirmation

* `go test ./pkg/store/ -run TestComparedWorkItems` checks that versions leave each other out, that other work still sees each of them, and what is refused.
* `go test ./pkg/httpapi/ -run TestAdmissionComparedWith` checks the route, the replay and the refusals.
* `go test ./internal/compat/` checks that the schema change is additive.

## Pros and Cons of the Options

### Build ADR-0135 first

* Good, because it reserves one budget, ends with one pull request and adds a judge.
* Bad, because it is a new kind of Shift, and it excludes tracker work.

### Compare in separate copies of the repository, or one version after the other

* Good, because Ploeg does not change.
* Bad, because a copy drifts from the original, and one after the other takes as long as all versions together.

### A switch per Team that turns the active work section off

* Good, because it is simple.
* Bad, because it hides real collisions from all other work of the Team.

## Re-evaluation triggers

* ADR-0135 is built.
* A version is found to have used another version's branch.

## More Information

* Amends what ADR-0123 lists as active work, for compared Work Items only. ADR-0135 stays proposed.
