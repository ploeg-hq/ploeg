---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A person chooses which version of a task to go on with, and the others stop

## Context and Problem Statement

Several agents can build one task, each as a version with a pull request of its own ([ADR-0215](0215-each-agent-that-builds-a-task-gets-a-work-item-of-its-own-and-they-are-versions-of-one-task.md)). There, the choice is the merge: a person merges one pull request and Ploeg closes the others.

The owner compared the versions of five tasks and put it differently on 2026-12-30: you must be able to choose which of the three becomes the pull request, and then go on with that one. Between comparing and merging there is work: a review by a colleague, a comment an agent handles, a check on a test environment. Under ADR-0215 all versions stay open during that time. Three ready pull requests for one task stand between a team's other work, reviewers cannot see which one counts, and what somebody changes in the tracker task goes to every version.

How does a person say which version the task goes on with, before anything is merged?

## Decision Drivers

* One pull request per task stands between a team's work, from the moment a person chose.
* After the choice everything goes on as for a task with one version: reviews, comments, edits of the task, taking it back.
* A choice can be changed as long as nothing is merged.
* The other versions stay comparable until the choice, with their pipeline and review.
* A consumer or person that knows nothing of a choice can still merge.

## Considered Options

* **The versions are drafts until a person chooses one, and the chosen one takes the task over**
* The chosen version is only marked, and the first version keeps the task
* No pull request exists until a person chose
* Only a label on the pull requests

## Decision Outcome

Chosen option: "**the versions are drafts until a person chooses one, and the chosen one takes the task over**". It adds a choice before the merge of point 7 of ADR-0215. That point stays true: without a choice, merging one version still ends the others.

1. **An offer is a draft.** While a task has several versions and nobody chose, a claim tells its writing Run to open the pull request as a draft (`openAsDraft`). Pipeline and review run as before. The agent a Team uses while another is only tried beside it ([ADR-0224](0224-an-agent-is-tried-next-to-the-one-that-stands-on-a-role-for-a-number-of-tasks.md)) opens a ready pull request, because that is the one people work with. A forge that refuses drafts gets a ready one.
2. **The choice.** `POST /api/v1/operator/work-items/{id}/choose` names the version. It needs a pull request. ploegd first makes sure that this pull request is open, and reopens it when Ploeg closed it before; when the forge refuses, nothing changes. Then it records the choice (`chosen_at`, `chosen_by`, audit `work_item.version_chosen`) and takes the draft mark off. When only that last step fails, the choice stands, and the answer and the tracker task say that a person must mark it ready.
3. **The task goes along.** The chosen version becomes the first version: the others name it in `version_of`. When a tracker holds the task, the tracker reference moves to it, with what Ploeg recorded about the task: its Epic, gate history, dependencies and premise check. The version that had it stays, with a reference of its own. So a new Assignment, an edit, a status, a comment and taking the task back reach the version people work with, through the code that already handles the first version. It keeps its branch.
4. **The others stop.** They are withdrawn with reason `another_version_chosen`, their Runs stop, and their pull requests are closed with a comment that names the chosen one. The branches stay.
5. **Another choice.** Choosing a stopped version opens its pull request again, in the state it had, and stops the one chosen before. After a merge there is nothing to choose. A task taken back from Ploeg cannot be chosen from; assign it again.
6. **It holds until the merge.** A new Assignment before the merge goes on with the chosen version. One after it starts anew, with the agents and versions of the board.

A consumer knows from `chooseVersion` in the Teams read that it can offer the choice.

### Consequences

* Good, because a team sees one ready pull request per task, and reviewers know which one.
* Good, because nothing about reviews, edits or taking back is written twice for a chosen version.
* Good, because a wrong choice costs one more choice.
* Bad, because a pipeline that skips drafts shows nothing until the choice. Such a repository compares without its checks, or says in its instructions that pull requests are opened ready.
* Bad, because a consumer without the choice shows drafts that a person has to mark ready on the forge before merging.
* Bad, because `versionOf` of a family names another Work Item after a choice. A consumer that stored it reads it again.
* Neutral, because the losing versions already cost what they cost. The choice saves only the Rounds that would still have come.

### Confirmation

* `go test ./pkg/store/`, `version_choice_test.go`: the chosen version takes the tracker task and its records over; a new Assignment, an edit and a review reach it on its own branch; a changed choice brings a stopped version back in the state it had; what cannot be chosen; who opens a draft.
* `go test ./pkg/shiftengine/`, `version_choice_test.go`: the pull request is reopened or refused, the draft mark comes off and the tracker task hears it, also when the forge refused; the others are closed and name the chosen one.
* `go test ./pkg/httpapi/`, `version_choice_test.go`: the route, its repeats and refusals against the published schema, and the claim's `openAsDraft`.
* `go test ./pkg/provider/...`: reopening and taking the draft mark off on Forgejo, GitLab and GitHub.
* `go test ./internal/ledger/` keeps this record in the index.

## Pros and Cons of the Options

### The chosen version is only marked, and the first version keeps the task

* Good, because no reference moves.
* Bad, because every place that acts on a tracker task needs a second lookup: assignment, edit, unassignment, close, status, comments, the sweep over closed tasks. One that forgets it starts the wrong agent.

### No pull request exists until a person chose

* Good, because nothing stands between a team's work before the choice.
* Bad, because pipelines and the agent review work on a pull request, so people would compare branches that nothing checked.

### Only a label on the pull requests

* Good, because it is a small change.
* Bad, because all versions stay mergeable and open, which is what the owner asked to end.

## Re-evaluation triggers

* A repository in use skips its pipeline for drafts, and people choose without seeing checks.
* In ten choices, three are changed afterwards: then people choose too early, and the comparison misses something.
* Somebody asks to go on with parts of two versions.

## More Information

* 2026-12-30: the owner asked to choose which version becomes the pull request to go on with. Built on that request; this record waits for the owner's acceptance.
* Adds to [ADR-0215](0215-each-agent-that-builds-a-task-gets-a-work-item-of-its-own-and-they-are-versions-of-one-task.md), which stays in force.
* GitHub takes a draft mark off only through its GraphQL API ([`markPullRequestReadyForReview`](https://docs.github.com/en/graphql/reference/mutations#markpullrequestreadyforreview)); GitLab and Forgejo do it with the title.
* Code: [`pkg/store/version_choice.go`](../../pkg/store/version_choice.go), [`pkg/shiftengine/version_choice.go`](../../pkg/shiftengine/version_choice.go), [`pkg/httpapi/version_choice.go`](../../pkg/httpapi/version_choice.go).
