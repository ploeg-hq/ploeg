---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A person takes an answer, and that finishes the Work Item

## Context and Problem Statement

A task can be a question: "which checks block a merge?". The writer then changes nothing and answers. The Shift closes `nothing_changed`, the Work Item stops at `needs_human`, and the answer stands in the Run's report and, when a tracker holds the task, in a comment that says to close the task.

Work a person started in an Operator Consumer has no task to close. The only way to end it was to cancel it, which records that somebody took the work back. And a person who did close the task in the tracker ended the Work Item as `withdrawn` too, so every question that was answered well counts as work nobody wanted.

On 2026-12-30 the owner looked at such a Work Item and asked what he was looking at, and where the button was.

How does a person say that the answer is what they needed?

## Decision Drivers

* One press ends a question that was answered.
* The record tells answered work from work that was taken back.
* Nothing ends by itself: whether an answer is right is for the person who asked.
* Nothing starts and nothing is spent.

## Considered Options

* **A command of a person that settles the Work Item as done**
* The Shift ends the Work Item as done by itself
* The person does the Work Item themselves and finishes it

## Decision Outcome

Chosen option: "**a command of a person that settles the Work Item as done**", because only the person who asked knows whether they were answered.

1. **When.** `awaitsAnswerTaken` on a Work Item says that its last Shift closed `nothing_changed`, that it waits at `needs_human` and that no person does it themselves.
2. **The command.** `POST /api/v1/operator/work-items/{id}/take-answer` takes no body. The Work Item becomes `done`, audited as `work_item.done` with reason `answer taken` and the person. A repeat changes nothing and says `replayed`. Anything else than a waiting answer is refused with 409 `no_answer_to_take`.
3. **The tracker.** The task is set to done where a merge would do that (`PLOEG_TRACKER_DONE_ON_MERGE`), without a comment. `taskDone` in the answer says whether it was.
4. **Closing the task means the same.** A person who closes the task of a Work Item whose answer waits took the answer, so the Work Item becomes `done` and not `withdrawn`.
5. **Asking on** is the requeue that exists, with a note.

### Consequences

* Good, because work that was answered no longer waits for a person for ever, nor reads as withdrawn.
* Good, because a consumer can offer one button and knows from one field when.
* Bad, because a writer that changed nothing for a poor reason can be taken for an answer. The person reads its words first.
* Neutral, because a consumer that does not know the command goes on as before.

### Confirmation

* `go test ./pkg/store/`, `answer_test.go`: the answer is taken once, what is refused, and that closing the task settles it as done.
* `go test ./pkg/httpapi/`, `answer_test.go`: the route, its repeat and refusals against the published schema, `awaitsAnswerTaken` before and after, and the tracker task.
* `go test ./internal/ledger/` keeps this record in the index.

## Pros and Cons of the Options

### The Shift ends the Work Item as done by itself

* Good, because a good answer needs no press.
* Bad, because a wrong answer, or a writer that gave up without a change, then disappears from what waits for a person.

### The person does the Work Item themselves and finishes it

* Good, because the two commands exist ([ADR-0227](0227-a-person-does-a-work-item-themselves-and-ploeg-reads-their-pull-request-on-it.md)).
* Bad, because the record then says that a person did what an agent did, and the figures of agents leave it out.

## Re-evaluation triggers

* People take answers within seconds, without reading, in more than half of the cases: then the press is a habit and not a judgement.
* A tracker shows an answer in a field of its own, so that taking it can happen there.

## More Information

* 2026-12-30: built on the owner's question; this record waits for the owner's acceptance.
* Code: [`pkg/store/answer.go`](../../pkg/store/answer.go), [`pkg/httpapi/answer.go`](../../pkg/httpapi/answer.go).
