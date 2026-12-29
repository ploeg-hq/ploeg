---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A Role whose Run ends stuck goes on once with the agent a person chose for that

## Context and Problem Statement

An agent that cannot go on ends its Run `stuck`, and so does Ploeg for an agent that used up its turns or its time without a change ([ADR-0214](0214-a-writing-run-that-runs-out-of-time-without-a-change-waits-for-a-person.md)). The Shift then stops and a person is asked (R4). That is right when the task lacks something. It is slow when another agent, with a stronger model or another Harness, would simply finish the work.

People now put agents of their own on the steps of the work ([ADR-0218](0218-a-choice-for-a-role-also-carries-the-instructions-skills-tools-and-limits-of-the-consumers-agent.md)). On 2026-12-29 the owner approved a concept in which each of those agents says what happens when it gets stuck: ask me, or hand over to another agent. ADR-0218 names that as a reason to look again.

Who goes on when a Run ends stuck, how often, and what does the next agent know?

## Decision Drivers

* A stuck Run without anybody to go on still reaches a person at once.
* A person sees one answer to one task, and is not told that a step is stuck while an agent works on it.
* It cannot go round in circles, and it costs at most one more Run per Role.
* A Work Item says by itself what its Runs will do, also after the consumer changed or removed an agent.

## Considered Options

* **A choice for a Role names who goes on, and Ploeg hands the Role over once, in the same Round**
* The consumer watches for a stuck Run, changes the choice and restarts the Work Item
* A Team's plan names a second agent per Role

## Decision Outcome

Chosen option: "**a choice for a Role names who goes on, and Ploeg hands the Role over once, in the same Round**", because the Shift keeps its place in the plan, its branch and its budget, and it works for tracker tasks that no consumer follows.

1. **The request.** An entry in `roles`, on an admission or a tracker binding, can carry `whenStuck`: the same parts as the entry itself, without a `role` and without a `whenStuck` of its own. The same rules and refusals hold for it. The Teams read says `handOver: true`.
2. **When.** Every acting Run of the Round has finished, at least one ended `stuck`, and each stuck Role has a `whenStuck`. When one of them has none, the Shift stops for a person as before. Questions for a person, a leaked credential, a person who took over, a settled pull request and a closed task go first.
3. **Only after an agent worked.** A Run that Ploeg ended before an agent started, because the repository is not ready or no push credential can be made, is not handed over. The next agent would meet the same.
4. **How.** The current Round opens again for the stuck Roles, as it does after a failed Run ([ADR-0019](0019-a-failed-writing-run-reopens-its-round.md)). In the same transaction `whenStuck` becomes the Work Item's choice for the Role, so later Runs of that Role are done by the agent that took over, and a second `stuck` goes to a person.
5. **What the next agent knows.** It works on the same branch. Its briefing starts with why the agent before it stopped, what that one says it did and what it found.
6. **What counts.** Whether the Round succeeded is read from the agent that went on. The stuck Run keeps its Outcome, its cost and its agent in every read. Attempts that failed are counted for the new agent from zero. No comment goes to the pull request or the task for the Run that was taken over.
7. **How a reader tells.** A stuck Run with a later Run of its Role in the same Round was handed over. Nothing else opens a Round again for a Role that reported, so no column holds it. The audit log has `role.handed_over` with both agents' names.
8. **Storage.** `whenStuck` is kept inside the Role's entry in `role_choices`, and its instructions in `role_instructions` under `<role>/whenStuck`, out of reach of dashboards. No migration is needed.

### Consequences

* Good, because a cheap agent can try first, and a person is asked only when the stronger one is stuck too.
* Good, because results per agent stay honest: the first agent's Run still says `stuck`.
* Bad, because an agent that is stuck on a missing answer costs a second Run before the person hears of it. An agent that asks its question by id is not handed over; one that writes it in its stuck reason is.
* Bad, because the second Run comes out of the same Shift budget. A pool that cannot pay for it closes the Shift on its budget.
* Neutral, because a Run that keeps failing is not handed over. It is retried and then waits for a person, as before.
* Neutral, because restarting the Work Item goes on with the agent that took over. A new Assignment starts with the binding's own choice again.

### Confirmation

* `go test ./pkg/shiftengine/`, `hand_over_test.go`: a stuck writer and a stuck reader are taken over in their Round and the plan goes on, a second stuck Run goes to a person, and so does one that nobody was chosen for or that no agent worked on.
* `go test ./pkg/store/`, `role_choices_test.go`: the swap, the claim, the attempts of the new agent, and an audit log without instructions.
* `go test ./pkg/httpapi/`, `role_choices_test.go` and `take_over_briefing_test.go`: admission, binding and reads against the published schema, each refusal, and what the next agent reads.

## Pros and Cons of the Options

### The consumer restarts the Work Item

* Good, because Ploeg needs nothing new.
* Bad, because a restart closes the Shift: the task hears that it is stuck, and the budget and the fix rounds start again.
* Bad, because a consumer that is down leaves the work waiting, and tracker tasks have no consumer that must act.

### The Team's plan names a second agent

* Good, because it holds for all work of the Team.
* Bad, because agents belong to people and their projects, and a plan belongs to whoever runs Ploeg.

## Re-evaluation triggers

* More than one in three handed-over Runs ends stuck as well.
* People want more than one agent in line, or a hand-over after repeated failures.
* A person wants to be told at the moment of the hand-over.

## More Information

* 2026-12-29: the owner approved the concept with "When it gets stuck: ask me, or hand over to". Built on that request; this record waits for the owner's acceptance.
* Answers the third re-evaluation trigger of [ADR-0218](0218-a-choice-for-a-role-also-carries-the-instructions-skills-tools-and-limits-of-the-consumers-agent.md) and leaves its rules in place.
* Code: [`pkg/shiftengine/hand_over.go`](../../pkg/shiftengine/hand_over.go), [`pkg/store/hand_over.go`](../../pkg/store/hand_over.go), [`pkg/work/role_choice.go`](../../pkg/work/role_choice.go).
