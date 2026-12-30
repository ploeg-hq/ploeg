---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A person does a Work Item themselves, and Ploeg reads their pull request on it

## Context and Problem Statement

People do part of the work themselves, in a terminal, an editor or a cockpit for several agents such as Orca. Today that work does not exist for Ploeg. A task no agent got has no Work Item, so a session on it belongs to nothing. A person's pull request can be read, but only as separate work, for listed authors, by route ([ADR-0109](0109-a-pull-request-someone-else-opened-is-read-by-a-team-on-the-pull-request.md)). And the film and the result per criterion ([ADR-0217](0217-ploeg-has-the-change-shown-after-ci-passed-and-before-a-person-is-asked-to-review.md)) exist only for what an agent delivered.

On 2026-12-30 the owner asked for people who work in such a cockpit to be able to do everything there that they can do with work they hand to Ploeg.

How does work a person does themselves get a place in Ploeg, without an agent touching it?

## Decision Drivers

* A person's branch is theirs. No agent pushes to it, whatever a verdict, a failed check or a webhook says.
* Saying "I do this" costs nothing. Only a review that somebody asked for spends.
* One task has one Work Item, whoever does it, and whoever goes on with it.
* The tracker shows that somebody works on the task, and nobody gets a comment about their own work.
* Everything that shows a change to a person works the same for a person's change.

## Considered Options

* **A Work Item records that a person does it, and a Shift on it only reads**
* A new origin, or a new kind of Work Item, for work of people
* Route every person's pull request through Pull Request Reading
* The consumer keeps a list of its own

## Decision Outcome

Chosen option: "**a Work Item records that a person does it, and a Shift on it only reads**", because the task, the review, the proof and the merge then stay on one Work Item, also when agents had it first or get it later.

1. **Starting.** `POST /api/v1/operator/own-work` names a Work Item, or a tracker task, or a title, with a Team and a registered target. Ploeg makes the Work Item when there is none and stores a row in `own_work`: who, on which branch, since when. No Shift opens and nothing is reserved. The target need not be ready for agents. It is refused while agents work on the Work Item or their pull request waits, and when somebody else does it.
2. **The states stay.** Work without a pull request, and work that needs the person again, is `needs_human`. With an open pull request it is `awaiting_review`. There is no new state, so every reader keeps working, and `ownWork` on the Work Item says whose turn it is.
3. **The pull request.** Ploeg follows the branch: a webhook brings the pull request at once, the review reconcile finds it otherwise. A pull request from a fork is not taken. A person can also name one by its number.
4. **The review.** On request, or once the pull request is open when the person asked for that at the start. A Shift opens with the reading Roles of the Team's last review Round, on the person's branch, with the pool of the request. The findings go to the pull request. An approval ends as `awaiting_review`. A request for changes, failed CI or an empty pool ends as `needs_human`. No writer is planned, and no fix Round, repair or rework starts.
5. **The proof.** The Shift ends as any other does, so CI is waited for, and the film and the result per criterion are made for the person's pull request too.
6. **Handing over.** The person gives the work to the Team's agents with `hand-over`, or by an ordinary Assignment. The agents then run the whole plan with a budget of their own, on the person's branch when there is a pull request. A review that still runs finishes first. From then on the Work Item is the agents'.
7. **Ending.** A merge ends it as `done`. A pull request closed without a merge goes back to the person, and the next one is taken. Work without a pull request, such as a setting, is ended by the person with `finish`. A task that is closed on the tracker ends it too.
8. **The tracker.** Ploeg moves the status and writes no comments, except one that the pull request was merged. An unassignment or a cancelled Assignment leaves the person's work alone.
9. **Who may.** The person the consumer proves or names. A command of another person is refused; to go on without them, somebody assigns the task to Ploeg or cancels the Work Item.
10. **Figures.** The delivery facts say from when to when a person did it, and not who. The figures of agents leave it out. No column of `own_work` is granted to dashboards.

### Consequences

* Good, because a person's change gets the same reader, the same film and the same place as an agent's.
* Good, because agents can finish what a person started, and a person what agents started, on one Work Item.
* Good, because a consumer or a cockpit needs five routes and no tracker or forge credential.
* Bad, because `needs_human` now also means "somebody is on it". A consumer must read `ownWork` before it asks a person for something.
* Bad, because a pull request with another branch name than Ploeg expects is not found until the person names it.
* Neutral, because a pull request an author route also covers is read once: whoever takes it first owns it.

### Confirmation

* `go test ./pkg/store/ -run 'Own|Assignment'`, `own_work_test.go`: each start and refusal, the binding, the review, the hand-over, the finish, and that no writer is ever queued while the work is the person's.
* `go test ./pkg/shiftengine/`, `own_work_test.go`: from an opened pull request through review, proof and merge; a request for changes and failed CI that stay with the person; drafts and forks; an Assignment during a review.
* `go test ./pkg/httpapi/`, `own_work_test.go`: every route against the published schema, each refusal, the webhook, and that the facts name nobody.
* `go test ./pkg/taskprompt/`, `ownwork_test.go`: the reader writes to the person.

## Pros and Cons of the Options

### A new origin, or a new kind of Work Item, for work of people

* Good, because every query could tell the two apart by one column.
* Bad, because work changes hands. An origin says where work came from, and would have to be rewritten each time.

### Route every person's pull request through Pull Request Reading

* Good, because it exists.
* Bad, because the review becomes a second Work Item beside the task, a route needs an operator and a list of authors, and nothing exists before the pull request does.

### The consumer keeps a list of its own

* Good, because Ploeg does not change.
* Bad, because two consumers would not see each other's list, an Assignment would start agents on work a person does, and the review and the proof live in Ploeg.

## Re-evaluation triggers

* People stop saying that they do a task because it takes longer than the task's first step.
* More than one in five pull requests of own work has to be named by its number.
* An agent pushes to a branch while the work is a person's.
* A person wants a colleague, or an agent of their own that Ploeg runs, to go on with half of the work.

## More Information

* 2026-12-30: built on the owner's request; this record waits for the owner's acceptance.
* Code: [`pkg/store/own_work.go`](../../pkg/store/own_work.go), [`pkg/shiftengine/own_work.go`](../../pkg/shiftengine/own_work.go), [`pkg/httpapi/own_work.go`](../../pkg/httpapi/own_work.go).
* Contract: [A person does the work themselves](../contracts/README.md#a-person-does-the-work-themselves). Guide: [Do a Work Item yourself](../how-to/do-a-work-item-yourself.md).
* [ADR-0077](0077-ploeg-knows-work-sources-and-change-destinations-never-vendors.md) is why no cockpit is named in the contract: any consumer uses the same five routes.
