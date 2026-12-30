---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A person does a writing Run on their own computer, and the forge decides what they delivered

## Context and Problem Statement

People run coding agents on their own computer, in a cockpit such as Orca or T3 Code, on a subscription they already pay for. They can follow the agent, steer it and use what only their computer has. Work that Ploeg hands out never reaches that place. A Run that a person's own client carries exists ([ADR-0112](0112-a-claude-environment-run-uses-the-claude-login-of-the-person-it-acts-for.md)), but it is dispatched to a Team's Claude environment and settled by that environment's runner. A machine that pulls Runs with a worker on it is proposed and not built ([ADR-0143](0143-a-persons-machine-is-a-personal-cell-and-a-run-gets-a-capability-only-when-its-person-grants-it.md)).

On 2026-12-30 the owner asked for the whole chain: choose "on my computer" for a task, the person's own cockpit picks it up, and the pull request comes back into Ploeg.

How does a Run get done on a computer Ploeg does not control, by an agent it did not start, and still count as a Run of the Shift?

## Decision Drivers

* The rest of the Shift stays the same: the reviewer reads the pull request, a fix round follows, the budget and the record are right.
* Ploeg believes the forge, never the report ([ADR-0059](0059-delivery-facts-come-from-the-forge-never-from-the-agents-outcome.md)). That must hold more strongly here, because no worker of Ploeg's was there.
* Ploeg names no cockpit and no vendor ([ADR-0077](0077-ploeg-knows-work-sources-and-change-destinations-never-vendors.md)).
* Ploeg stores and relays no login of a person, and hands the person none of its own credentials.
* It starts only because the person it acts for asked for it.

## Considered Options

* **A Harness key `own-computer` whose Run the person takes, hands in or hands back, with the pull request opened and read by ploegd**
* Reuse the claim of ADR-0112 and give the person's cockpit the Run credential of the worker run API
* Wait for the personal cell of ADR-0143
* Do the work outside Ploeg and register the pull request afterwards

## Decision Outcome

Chosen option: "**a Harness key `own-computer`**", because it needs nothing on the person's computer but git and an HTTP call, it hands out no credential, and everything after the Run is the Shift as it was.

1. **The choice.** In the Teams an operator names (`executor.ownComputer.teams`, or `*`), every Role that writes offers `own-computer` beside its own Harness. It is chosen as any Harness is: for a Work Item, for a Role ([ADR-0216](0216-an-admission-or-a-tracker-binding-may-choose-a-harness-and-a-model-for-each-role.md)) or on a tracker binding. It is never a default. A Role that reads does not offer it, so that nobody judges their own work. It cannot be tried beside another agent ([ADR-0224](0224-an-agent-is-tried-next-to-the-one-that-stands-on-a-role-for-a-number-of-tasks.md)) and cannot prepare a repository ([ADR-0194](0194-a-repository-missing-only-its-instruction-file-may-receive-one-run-that-adds-it.md)).
2. **Waiting.** The Run is stored with carrier `client` and no model, because Ploeg does not know which one the person's agent uses. Its Work Item waits as `needs_human` with `waitingForClient.harness: own-computer`. No worker claims it, and neither does the claim of ADR-0112.
3. **Take.** `POST /api/v1/operator/work-items/{id}/take` by the person the Run acts for starts it. The answer says which branch to work on, where it starts and what to tell the agent: the prompt a worker composes, followed by the rules for a computer that is not Ploeg's. It holds no credential. Taking it again answers the same Run, so a lost answer or another computer costs nothing.
4. **What it holds.** The writer's Lease, for 168 hours unless the operator says otherwise. It takes no budget from the Shift and no place under the Team's `maxRunning`, because it uses neither. When the time is over the Run ends as a lost worker's does, and the next one waits for the person again. What was pushed stays on the branch.
5. **Hand in.** `POST .../hand-in` by that person, with the report their agent wrote if there is one. ploegd looks on the forge for an open pull request on the Run's branch. When there is none and the branch holds a commit its base lacks, ploegd opens it with its own forge account, with the title and description from the report. The Run delivered when the head moved since a Run last delivered. A branch without a new commit is refused with `nothing_pushed` unless the report says why nothing had to change. Only `stuck` with a reason is taken from the report as it is. Its usage is dropped: that money is the person's, not the Shift's.
6. **Hand back.** `POST .../hand-back` puts the Run back to waiting, as if nobody had taken it. With `toAgent` the Role's normal agent does it, now and in later Rounds. That also works before anybody took the Run, and for a Run whose person Ploeg does not know.
7. **Who starts it.** Only the person the Run acts for. Nothing in Ploeg starts an agent on their computer.
8. **Reviews by another model.** A Team whose plan sets `independentReview.model` ([ADR-0163](0163-a-reviewer-reads-the-base-branchs-instruction-files-and-a-team-can-require-a-reviewer-unlike-its-writer.md)) cannot be named, and `*` leaves it out: nothing proves which model the person's agent ran.

The words "own computer" are the product's: a cockpit is one way to do the work there, and so is an editor.

### Consequences

* Good, because the pull request is opened by Ploeg's account, so the person who did the work can approve it where a forge refuses an author's own approval.
* Good, because a person may also do the work by hand: hand in needs a branch, not an agent.
* Good, because the reviewer, the fix rounds, the change proof and the merge work as they did.
* Bad, because the agent there can do what its person can do. Ploeg isolates nothing, watches for no leaked secret in its output, and cannot stop what it spends.
* Bad, because the person needs push rights to the repository itself. A fork is not read.
* Bad, because the checks a worker runs before it reports ([ADR-0046](0046-the-worker-verifies-a-writing-runs-checkout-and-ploegd-never-asks-the-agent.md)) do not run. The forge's CI and the reviewer are what is left.
* Neutral, because a Team behind a credential gateway ([ADR-0197](0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md)) can offer it: the gateway guards Ploeg's credentials, and none of them leaves it. The operator decides whether that Team's repositories may be worked on elsewhere.
* Neutral, because ADR-0143 stays as proposed. A personal cell runs Ploeg's worker on the machine and so keeps the branch fence, the checks and the budget. This record is for a machine that runs none of Ploeg's code. When both exist, a person who wants those guarantees chooses the cell.

### Confirmation

* `go test ./pkg/httpapi/`, `own_computer_test.go`: which Roles offer it, who may take it, the whole way to a reviewer's Run, a fix round on the same branch, no change, stuck, both ways of handing back, an unknown person, capacity, the budget and an expired take, each response against the published schema.
* `go test ./pkg/provider/...`, `open_test.go`: a pull request is opened once on GitHub, GitLab and Forgejo, and a branch that was never pushed or holds nothing new opens none.
* `go test ./pkg/taskprompt/`, `own_computer_test.go`: the prompt pushes one branch and opens nothing.
* Not confirmed: a cockpit on a person's computer against a live forge. The first consumer's own tests cover that.

## Pros and Cons of the Options

### Reuse the claim of ADR-0112 with a Run credential

* Good, because the routes exist.
* Bad, because the person's agent would report its own delivery and ploegd would have to believe it.
* Bad, because a run token, a control token and a forge credential would lie on a computer Ploeg knows nothing about, for days.
* Bad, because the claim takes budget and a lease that a laptop that sleeps cannot renew.

### Wait for the personal cell

* Good, because it keeps every guarantee of the worker.
* Bad, because it needs enrolment, a worker, a container runtime and an egress proxy on every computer, and the person still does not see the work in the cockpit they use.

### Register the pull request afterwards

* Good, because it needs no Run at all, and it fits work a person started on their own.
* Bad, because the task on the tracker says that nobody works on it, the earlier Rounds never reach the person's agent, and a fix round has nobody to go to.

## Re-evaluation triggers

* A credential or client code leaks through a Run on a person's own computer.
* One in five of these Runs ends because its time was over.
* Reviewers send back these Runs twice as often as an agent's in a month with at least twenty of them.
* The personal cell of ADR-0143 is built.
* Anthropic or another vendor changes what a personal subscription may be used for.

## More Information

* 2026-12-30: the owner asked for the integration with the cockpits people use. Built on that request; this record waits for the owner's acceptance.
* Code: [`pkg/httpapi/own_computer.go`](../../pkg/httpapi/own_computer.go), [`pkg/store/own_computer.go`](../../pkg/store/own_computer.go), [`pkg/shiftengine/deliver_branch.go`](../../pkg/shiftengine/deliver_branch.go), [`pkg/provider/open.go`](../../pkg/provider/open.go).
* How to switch it on: [Let people do a task on their own computer](../how-to/let-people-do-a-task-on-their-own-computer.md).
