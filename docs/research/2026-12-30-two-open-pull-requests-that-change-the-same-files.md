# Two open pull requests that change the same files

Status: research record, 2026-12-30. Evidence for [ADR-0226](../adrs/0226-a-writing-run-fits-its-pull-request-beside-the-others-that-are-open-before-review.md).

**Question.** How often do pull requests that are open at the same time conflict, and would a trial merge before review have said so?

**Method.** All 613 pull requests merged in December in this repository and in the one next to it by the same people, without the dependency updates. Most were written by agents in a person's own session, not by Runs, up to 17 open beside each other.

A conflict counts when somebody resolved it: a merge commit on the branch of a pull request that takes in the trunk, whose two parents `git merge-tree` cannot merge. A conflict resolved in a rebase leaves no trace, so the numbers are a lower bound.

For the trial, every pull request was put back at each moment it got a new head: 1,335 moments of 610 pull requests. At each one the worker's own code ([`pkg/worker/open_changes.go`](../../pkg/worker/open_changes.go)) merged that head with every other pull request open at that moment, at the head it had then and on the trunk of then. No model took part, so this measures what is found and not what an agent does with it.

## Results

### How often

| | Pull requests |
| --- | --- |
| Merged in December | 613 |
| Changed a file that another open one changed too | 358 |
| Had at least one conflict that somebody resolved | 83 |

Those 83 resolved 125 conflicts. In 27 of them only documentation conflicted, mostly a list to which everybody adds a line.

### What the trial finds

| The work it conflicted with was | Conflicts | Found by the trial |
| --- | --- | --- |
| Open at that moment | 48 | 46 |
| Opened later | 15 | 12 |
| Merged already | 44 | 9 |
| Not traced to one pull request | 18 | 8 |
| **Together** | **125** | **75** |

Of the two that were missed, one got its last commit before the other pull request was opened, so there was no moment to try. The other conflicted with the trunk itself, and the trial leaves such a pull request out and counts it as not tried.

What had merged already is not for the trial to find: the writer takes that in before the hand-off, and again when a conflict appears later ([ADR-0146](../adrs/0146-a-writing-run-rebases-onto-its-base-branch-and-passes-its-repositorys-fast-check-before-review.md)).

### What it says too often

The trial found 145 pairs that conflicted at some moment.

| What happened to the pair | Pairs |
| --- | --- |
| Somebody resolved a conflict in the second one, in the same files | 82 |
| The second took in the branch of the first before that one merged | 26 |
| One of the two was closed, or still open at the end of the month | 28 |
| The conflict was gone at the end, without a merge that resolved it | 9 |

So for at most 9 of the 117 pairs that both merged, a further turn could have been for nothing.

### What it costs

* One moment takes 0.13 seconds of git in the middle and 0.29 seconds at the 95th percentile, for seven other open pull requests in the middle.
* 78 of the 610 pull requests would have had a further turn of their agent, because an older one conflicted: one in eight.

## What follows

* Sharing a file says little: 358 shared one and 83 conflicted. Merging on trial says which.
* The trial finds nearly every conflict with work that is still open, at a cost nobody notices.
* A third of the pull requests with a conflict had it only in documentation, mostly in a list to which everybody adds a line. One file for each entry prevents those without an agent.
* It does not say whether an agent resolves what it is shown, or what that costs. That is the measurement ADR-0226 waits for.
