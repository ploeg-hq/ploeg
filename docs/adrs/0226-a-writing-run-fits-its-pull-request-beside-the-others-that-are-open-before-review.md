---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A writing Run fits its pull request beside the others that are open before review

## Context and Problem Statement

Two Work Items often change the same files. Each gets its own agent, branch and pull request, and each pull request is fine by itself. The first one merges. The second one then conflicts, and somebody has to stop and look. On 2026-12-30 the owner asked where the two are reconciled before a pull request is ready, because that moment had become a bottleneck.

Ploeg already does three things about it. A tracker's "waiting on" holds a Work Item until the other is done ([ADR-0123](0123-dispatch-waits-for-tracker-dependencies-and-an-opt-in-free-premise-check.md)). Agents that work at the same moment see how the other changed a shared file, when messages are on ([ADR-0220](0220-an-agent-is-told-things-at-its-next-step-and-says-things-while-it-works-and-ploeg-passes-nothing-on-by-itself.md)). And a writer takes in what already merged, before the hand-off and again when a conflict appears later ([ADR-0146](0146-a-writing-run-rebases-onto-its-base-branch-and-passes-its-repositorys-fast-check-before-review.md)).

Two gaps are left. ADR-0123's active work lists live Shifts, and a Shift closes when its pull request goes to review. So a new agent never hears of the pull requests that wait for a person, which is where most finished work is. And nothing ever compares two open pull requests, so the conflict is found by whoever merges the second one. In December, 48 of the 125 conflicts people and agents resolved in this repository and in one next to it were with work that was still open at that moment ([evidence](../research/2026-12-30-two-open-pull-requests-that-change-the-same-files.md)).

A merge queue does not close them. It tests finished pull requests together and sends back the one that does not fit; it changes neither.

How does work that is still open count, before a person is asked to review?

## Decision Drivers

* A person who merges three pull requests on one file resolves no conflict.
* What a second agent builds uses the names and formats of the first, instead of a version of its own.
* No agent waits for another, and none can block another.
* A colleague's pull request counts and is never changed.
* Each pull request can be merged without the others.
* It costs model spend only where a conflict is real.

## Considered Options

* **The writing Run sees the open pull requests, is merged with each on trial, and gets one turn to fit**
* An agent claims the files it changes and others wait
* One agent takes in all finished work and resolves what conflicts
* Each pull request is stacked on the one before it
* Only show which pull requests share a file

## Decision Outcome

Chosen option: "**The writing Run sees the open pull requests, is merged with each on trial, and gets one turn to fit**". It is off until a Team sets `fitOpenPullRequests: true`.

1. **What the agent sees at its start.** The prompt lists the pull requests open on the same base branch, newest first, with the files each one changes, in a section of 4,000 bytes. It asks the agent to use the names and formats they use, not to build again what one of them adds, and never to merge, rebase onto or push to one of them.
2. **What it sees while it works.** When the agent changes a file one of them changes too, it is shown how the other changed it: at most five files of 4,000 characters, as quoted data. A newer version is shown again. A warning without the patch changed nothing in the try of 2026-12-29, so the agent never gets only a warning.
3. **The trial.** When the agent is done, the worker merges its work with each open pull request that changes a file it changes too, one at a time and at most 20, with `git merge-tree`. No branch, checkout or pull request changes, and no model is called.
4. **One more turn.** When the trial finds a conflict, the agent is asked once to change its own work so that both can be merged. The prompt names the files and shows the other's change. It also says what git needs, which agents get wrong: one line between the two that neither changes. Copying the other's lines next to one's own still conflicts.
5. **Then it goes to review, whatever the second trial says.** After the push and the base sync of ADR-0146 the worker merges the delivered head on trial again and reports the result as `delivery.fit`. A conflict that is left never parks the Work Item. It says on the pull request which of the two goes first.
6. **The oldest goes first.** Of two that conflict, the pull request with the lower number goes first, and a draft never does. The rule needs no lock and no vote, and both sides reach the same answer.
7. **How long a result holds.** A result is about two commits. ploegd keeps the newest one of each Work Item in `pull_request_fits`. It takes a pull request out when it is merged or closed, and counts one that got a new head as not tried. When the Work Item's own head moved, its result is unknown. The operator API serves it as `pullRequest.fit`, null for unknown.
8. **What counts.** Every open pull request of the repository counts, a person's too, except those from a fork. Versions of one task are left out, because only one of them will be merged ([ADR-0215](0215-each-agent-that-builds-a-task-gets-a-work-item-of-its-own-and-they-are-versions-of-one-task.md)). A pull request that conflicts with the base branch itself is not tried: it has to change first. A file on which the Run's own work conflicts with the base branch is ADR-0146's to answer for and is not held against the other.
9. **Who does it.** The worker does, in a private repository in its own temporary directory, with the read rights its Run already has. The agent's checkout never holds another's branch, and the agent gets no new rights. ploegd lists the pull requests, because it holds the forge connection that can.

This adds to two records and changes neither. ADR-0123's active work stays the list of live Shifts. ADR-0146 still answers for the base branch, before the hand-off and after a merge.

### Consequences

* Good, because a conflict is met by the agent that wrote the change, while its session still knows why.
* Good, because the reviewer reads which pull request goes first instead of finding out at the merge.
* Good, because pull requests stay independent: any of them can be closed without touching the others.
* Good, because it finds nearly all of them: put back in December, the trial says so for 46 of those 48.
* Good, because a change that fits costs a second of git and no model call.
* Bad, because one in eight pull requests of December would have had a further turn, which costs model spend.
* Bad, because each other pull request takes room in the prompt, and an agent may follow one that is never merged.
* Bad, because the trial is about text. Two changes that merge can still break each other; the merge queue and CI find that.
* Bad, because the trial takes two at a time. Three that fit in pairs can still conflict together. The base sync and `rebaseOnConflict` stay for that.
* Bad, because the text of a pull request may try to steer its reader. Titles, paths and patches are quoted as data, as everywhere else ([ADR-0170](0170-tracker-and-forge-text-enters-the-prompt-in-an-untrusted-frame-it-cannot-close.md)).
* Neutral, because `exec`, `openhands` and a Claude environment session take no further turn. For the first two the result is still found and said; a Claude environment session gets none of it.

### Confirmation

* `go test ./pkg/worker/ -run TestThreeAgentsThatChangeOneFileDeliverPullRequestsThatMergeInEveryOrder`: three scripted agents change one file from the same commit on a real git server. Their pull requests merge in all six orders. The same test runs them without the setting and requires a conflict, so it cannot pass on work that never overlapped.
* The other tests of `pkg/worker/open_changes_test.go`: the list in the prompt, the patch while it works, the one further turn, the order in the findings, a draft, uncommitted work, a pull request that conflicts with its own base, a missing branch, a long history, and that nothing of it is in a directory the agent can write to.
* `pkg/httpapi/open_pull_requests_test.go`: versions, forks and its own pull request are left out; the route and the claim are silent while it is off; a forge that does not answer is no empty list.
* `pkg/store/pull_request_fits_test.go` and `pkg/shiftengine/review_fits_test.go`: when a result is dropped.
* `go test ./pkg/harness/ -run TestOpenPullRequestBodies` validates the bodies against `docs/contracts/`.
* `go test ./pkg/store/ -run TestWhatEachTrialMergeCameToIsCountedAndShown`: every result is counted in the metrics and the summary and told as an event.

In production the worker logs `merged the delivered head on trial with the open pull requests` for each delivery, with what conflicts, and `the change conflicts with open pull requests; the agent gets one more turn` for each further turn. `ploeg_pull_request_fits_total` counts the results and `ploeg_pull_request_conflicts_total` the conflicts that came up after the delivery ([how to read them](../ops/alerts.md#how-often-pull-requests-get-in-each-others-way)).

## Pros and Cons of the Options

### An agent claims the files it changes and others wait

* Good, because two agents never change one file at the same time.
* Bad, because in December 358 of 613 pull requests shared a file with another open one, and 83 had a conflict to resolve. A claim would have held back four for every one it helped.
* Bad, because an agent does not know its files when it starts, and a Run that dies keeps its claim.
* A person who knows that two tasks belong after each other says so on the tracker, which ADR-0123 already follows.

### One agent takes in all finished work and resolves what conflicts

* Good, because one mind sees the whole.
* Bad, because it resolves changes it did not write, after both authors are gone.
* Bad, because everything waits for it, and its mistakes land in everybody's work.

### Each pull request is stacked on the one before it

* Good, because the second one holds the first and cannot conflict with it.
* Bad, because the reviewer of the second waits for the first, and closing the first breaks the second.

### Only show which pull requests share a file

* Good, because it is cheap, and an operator consumer does so today.
* Bad, because most that share a file merge without a conflict, so the warning is about nothing four times out of five.

## Re-evaluation triggers

* Three rounds of three tasks on one file were built with it and three without, with a real model. Compare the conflicts a person met, the spend and the time. Without fewer conflicts, take it out.
* In a month, more than half of the further turns end with the conflict still there: `conflicts_after_turn` grows faster than `fits_after_turn` in `ploeg_pull_request_fits_total`.
* Three pull requests that fitted in pairs conflict together more than twice in a month.
* A repository has more than 50 pull requests open at once, or reading them takes more than a minute of a Run.
* A forge offers a trial merge of two pull requests itself.

## More Information

* 2026-12-30: the owner chose to build it. It is turned on for a first Team only after the measurement above. This record waits for the owner's acceptance.
* Code: [`pkg/worker/open_changes.go`](../../pkg/worker/open_changes.go), [`pkg/boardview/open_pull_requests.go`](../../pkg/boardview/open_pull_requests.go), [`pkg/httpapi/open_pull_requests.go`](../../pkg/httpapi/open_pull_requests.go), [`pkg/store/pull_request_fits.go`](../../pkg/store/pull_request_fits.go), [`pkg/shiftengine/review_fits.go`](../../pkg/shiftengine/review_fits.go).
