---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# An agent is tried next to the one that stands on a Role, for a number of tasks

## Context and Problem Statement

People put agents of their own on the steps of the work ([ADR-0218](0218-a-choice-for-a-role-also-carries-the-instructions-skills-tools-and-limits-of-the-consumers-agent.md)). Before they replace one they want to see the new one at work, on their own tasks, without a risk to those tasks. On 2026-12-29 the owner approved a concept in which a Team page says "Rosa also reviews the next 5 tasks. Its verdict is kept, and does not count", and for a builder "You merge the best one".

Ploeg already has both halves. A shadow reader is recorded and never acts ([ADR-0096](0096-a-shadow-reader-records-its-verdict-and-never-acts.md)), but it is a Role an operator adds to a plan. A version is a second pull request for the same task ([ADR-0215](0215-each-agent-that-builds-a-task-gets-a-work-item-of-its-own-and-they-are-versions-of-one-task.md)), but it is made for every task of a List and differs by Harness alone.

How does a person try an agent on a few real tasks, whatever the step, and when does it stop?

## Decision Drivers

* The work goes on exactly as it would without the trial: the same Runs, the same verdicts, the same budget.
* It ends by itself. Nobody has to remember to turn it off.
* One trial is one count, also when its tasks come from several Lists and from work people start by hand.
* The result is about the agent that was named, never about a stand-in.

## Considered Options

* **A choice for a Role names an agent to try, and Ploeg starts it beside a reader or as a version of a writer**
* The consumer starts the extra work itself
* An operator adds a shadow Role to the plan

## Decision Outcome

Chosen option: "**a choice for a Role names an agent to try, and Ploeg starts it beside a reader or as a version of a writer**", because it needs no plan change, it reaches tracker tasks that no consumer sees arrive, and only Ploeg can hold one count for all of them.

1. **The request.** An entry in `roles`, on an admission or a tracker binding, can carry `trial`: the same parts as the entry itself, with a `ref`, the consumer's own id of the trial, and `tasks`, from 1 to 100. It has no `role`, no `whenStuck` and no `trial` of its own. The same rules and refusals hold for it. The Teams read says `trials: true`.
2. **Beside a reading Role.** When a Round with that Role opens, Ploeg adds a shadow Run of the same Role with the tried agent. ADR-0096 holds for it: its verdict and findings are kept, act on nothing and reach nobody's pull request, and it is not run again when it fails. The Round waits for it.
3. **Beside a writing Role.** When a Round with that Role opens, Ploeg queues the task once more as a version, with the tried agent on that Role and the same choices for the others. ADR-0215 holds for it: its own branch, budget and pull request, and merging one closes the other. The version runs the whole plan. Its Runs also read the files somebody added to the task, because nobody sees the version arrive to add them again.
4. **Which tasks.** Work that a person gave to Ploeg, on a tracker or through a consumer. Not a repair, a review of someone else's pull request, or a version. A task is tried once, at the first Round of the Role: a fix round or a restart tries nothing again.
5. **When it stops.** Ploeg counts the tasks of the Team that have a Run or a version with this `ref`, under a lock, and starts nothing once there are `tasks` of them. A Run that was withdrawn before a worker started it does not count.
6. **What it costs.** The budget of the Shift goes up by what the tried reader may spend, so the trial cannot starve the work. That needs a Role with a cap, and a reading Role without one is refused with `trial_needs_a_cap`. A tried writer costs what a version costs.
7. **Never a stand-in.** Where the Role no longer offers the Harness or the model of the tried agent, nothing is tried. A Harness that runs in a person's own client is refused with `trial_needs_a_worker`, because Ploeg cannot start it.
8. **What readers see.** Every such Run has `trial` with the `ref`, and so has the version in `versions`. The task on the tracker hears from both versions, and each names the agent a person made. The audit log has `trial.started`, without instructions. The two columns named `trial` are not granted to dashboards.

### Consequences

* Good, because replacing an agent becomes a decision on results of one's own work.
* Good, because the results of the usual agent do not change while another is tried.
* Bad, because a Round with a tried reader takes as long as the slower of the two.
* Bad, because a tried builder also pays for its own tests and reviews.
* Bad, because taking the trial off a binding does not reach the tasks that already carry it. They were admitted with it, as with every choice.
* Neutral, because an item whose label brings other agents ([ADR-0223](0223-a-tracker-binding-may-choose-other-agents-for-the-items-that-carry-a-label.md)) for the Role is not tried: that line replaces the whole choice for the Role.
* Neutral, because a task that already has six versions is not tried with another builder.

### Confirmation

* `go test ./pkg/store/`, `trials_test.go`: the claim, the budget and the reads of a tried reader, one trial per task, the count, no stand-in, and the version of a tried writer.
* `go test ./pkg/shiftengine/`, `trial_test.go`: whatever the tried reviewer says or fails at, the Shift ends as the usual one decided, and a usual reviewer that failed runs again.
* `go test ./pkg/httpapi/`, `role_choices_test.go`: admission, binding and reads against the published schema, and each refusal.

## Pros and Cons of the Options

### The consumer starts the extra work itself

* Good, because a version of a task that was started by hand can already be admitted that way.
* Bad, because tracker tasks have no consumer that must be awake when they are assigned, and nothing can be admitted beside a reader.

### An operator adds a shadow Role to the plan

* Good, because it works today for a reviewer.
* Bad, because it needs an operator, runs until someone removes it, and does not exist for a writer.

## Re-evaluation triggers

* People stop trials early because the second builder costs too much.
* A tried reader holds back more than one in ten Rounds for over ten minutes.
* People want to try an agent on tasks that are already merged.

## More Information

* 2026-12-29: the owner approved the concept with "Try it next to" and "also builds the next 5 tasks". Built on that request; this record waits for the owner's acceptance.
* Code: [`pkg/store/trials.go`](../../pkg/store/trials.go), [`pkg/work/role_choice.go`](../../pkg/work/role_choice.go), [`pkg/httpapi/role_choices.go`](../../pkg/httpapi/role_choices.go).
