---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A submitted review with comments sends the work back by itself

## Context and Problem Statement

[ADR-0219](0219-a-comment-that-calls-an-agent-sends-the-work-back-as-a-request-for-changes-does.md) let a comment start an agent when it calls one with `/ploeg` or by name. Its owner tried it and does not want a command: when a review is done, an agent has to pick it up, and the pull request and the task have to say so.

Until now a review started an agent only when its author chose "Request changes". The forge offers "Comment" first, and submitting a review that way is what most people do. Ploeg stored those comments for the next Run and started nobody, so the person waited for something that never came.

Two more things were off. On GitHub and Forgejo an agent got the summary of a review but none of the comments on lines, and nobody was asked to look again after the work. And the task of several versions ([ADR-0215](0215-each-agent-that-builds-a-task-gets-a-work-item-of-its-own-and-they-are-versions-of-one-task.md)) stayed on its review status while an agent worked on one of them again.

When is a person done reviewing, and what must the forge and the tracker show from then on?

## Decision Drivers

* A person who submits a review has finished saying what they want. Nothing else may be asked of them.
* A discussion between two people must still not start paid work.
* Who may send work back, and how often, stays as [ADR-0151](0151-a-request-for-changes-sends-work-back-only-from-a-named-or-writing-reviewer-and-only-up-to-a-cap.md) settled it.
* The status of a task and of a pull request must be true without anybody moving it.

## Considered Options

* **A submitted review that says something new sends the work back, whatever its end, unless it approves**
* Only "Request changes" and a comment that calls the agent, as it was
* Every comment sends the work back after some minutes of silence
* The pull request becomes a draft while an agent works on it

## Decision Outcome

Chosen option: "**a submitted review that says something new sends the work back, whatever its end, unless it approves**", because the forge already has a button that means "I am done", and people press it anyway.

1. **What counts.** A review submitted with "Comment" is a request for changes when it holds words no agent got yet: its summary, or a comment on a line. A review without new words starts nobody, and neither does approving. "Request changes" and a call with `/ploeg` work as before.
2. **What does not count.** A comment outside a review, on a forge that tells the two apart. It has no moment at which its author is done. On GitHub and Forgejo a single comment on a line is a review of its own, so it does count; a reply to somebody else on GitHub does not, unless it calls the agent.
3. **For whom.** The same switch (`reworkOnChangesRequested`), the same people and the same `maxReworks` as ADR-0151. A GitHub App that submits comments is not a person and starts nobody.
4. **One review, one round.** The comments, the summary and the end of one review are one round, in any order of arrival. A review submitted while an agent works gets the round after it.
5. **A review no webhook named.** GitLab tells Ploeg about a review through the state of its reviewer, which needs a free reviewer seat. Ploeg reads the other ones back from the merge request, for 24 hours. Older ones start nobody, so an upgrade does not wake up reviews people have dealt with.
6. **What the agent gets.** On every forge the comments on lines, with their file and line. On GitHub and Forgejo Ploeg reads them when the review arrives.
7. **What the forge shows.** Once the work waits for a person again, Ploeg asks everybody whose review it handled for a new one, now also on GitHub and Forgejo. The pull request then stands in their list of reviews to do.
8. **What the tracker shows.** The task moves to its started status when an agent takes the review up, and back to its review status after it, also when one of several versions is sent back. When a version stops, the task gets the status that its other versions leave it with: in review when one of them waits for a review, untouched while an agent works on another, and otherwise the status for work that needs a person. This replaces point 6 of ADR-0215 where it says that a version that stopped never moves the task.

### Consequences

* Good, because a person has nothing to learn: they review as they always do.
* Good, because comments on lines reach the agent on every forge.
* Good, because it adds no setting, no field on the wire and no table.
* Bad, because a review meant as praise or as a note to a colleague now starts a Run when it holds words and does not approve. `maxReworks` bounds it, and the agent is told to change nothing when nothing is asked.
* Bad, because five separate comments on GitHub are five reviews. Those that arrive before the agent started join its round, and the rest share the next one.
* Bad, because GitHub's REST API does not say which thread is resolved, so an agent there also gets a comment whose thread was resolved before the review was submitted.
* Neutral, because `/ploeg` stays for whoever wants an agent without a review on GitLab.

### Confirmation

* `go test ./pkg/httpapi/ -run 'Submitted|OnAForgeThatMakes|PastTheCap'` states what starts an agent and what does not, that one review is one round in four orders of arrival, that a review during a Run gets the next one, the 24 hours, and the message when the cap is reached.
* `go test ./pkg/provider/... -run 'Review|EveryReviewerIsAsked'` pins what each forge sends for a review, which comments belong to it and who is asked again.
* `go test ./pkg/shiftengine/ -run 'Version|TaskIsWorkedOnAgain'` pins the statuses a task gets.
* 2026-12-29, GitLab CE 19.7: a review submitted as "Comment" in the browser arrives as a merge request update in which that reviewer becomes `reviewed`, a second one as well, and one by a person without a reviewer seat only as the system note "left review comments".

## Pros and Cons of the Options

### Only "Request changes" and a comment that calls the agent, as it was

* Good, because nothing starts that nobody asked for.
* Bad, because the owner does not want a command, and "Request changes" is one choice among three that GitLab only offers to people who may approve.

### Every comment sends the work back after some minutes of silence

* Good, because it needs no review at all.
* Bad, because no number of minutes is right: too short cuts a review in two, and too long is the silence this record removes.
* Bad, because two people who discuss a change pay for a Run.

### The pull request becomes a draft while an agent works on it

* Good, because everybody sees that it is not ready.
* Bad, because many projects run no CI on a draft, and Ploeg waits for that CI before it asks for a review ([ADR-0119](0119-a-pull-request-is-ready-for-review-only-when-the-forges-ci-passed-on-its-head.md)).

## Re-evaluation triggers

* More than one in five reviews submitted without a verdict ends in a round that changed nothing.
* People reach `maxReworks` on work they would have gone on with.
* A Team on GitHub gets more rounds than reviews, because its people place comments one by one.
* GitLab sends an event for a review itself.

## More Information

* 2026-12-29: written after the owner tried ADR-0219 and asked that a finished review is picked up by itself, with the right statuses in the forge and the tracker.
* Extends [ADR-0219](0219-a-comment-that-calls-an-agent-sends-the-work-back-as-a-request-for-changes-does.md) and [ADR-0151](0151-a-request-for-changes-sends-work-back-only-from-a-named-or-writing-reviewer-and-only-up-to-a-cap.md).
* Code: `asSubmitted`, `asksIn` and `hearSubmittedReview` in `pkg/httpapi/forge_followup.go`, `saysSomethingNew` in `pkg/store/followup.go`, `ReviewCommentsBy` and `RequestReview` in `pkg/provider/github/reviews.go` and `pkg/provider/forgejo/reviews.go`, `statusAfterStop` in `pkg/shiftengine/versions.go`.
