---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# An agent is told things at its next step and says things while it works, and Ploeg passes nothing on by itself

## Context and Problem Statement

Several agents often work on one project at the same time: two Work Items of one Epic, a feature and the repair beside it. What one of them decides or finds, another needs. On 2026-12-29 the owner asked how agents can talk with each other while they are busy, and chose to have it built and measured.

[ADR-0124](0124-agents-communicate-through-a-blackboard-of-four-owned-sources-that-ploeg-reads-at-a-version-vector.md) has a Run catch up at checkpoints: a board file refreshed every two minutes, which the prompt tells the agent to read before it pushes and before it gives its verdict, and one further prompt turn before an ACP agent finishes. A Run speaks only at its end, through `questions` ([ADR-0121](0121-findings-carry-ids-writers-answer-them-and-a-run-asks-instead-of-guessing.md)). So an agent that works for forty minutes learns after forty minutes that the endpoint it calls got another name, and the agent that renamed it could not say so before it was done. Two agents that change the same file find out at the merge.

ADR-0124 kept agents from talking because harnesses took one prompt turn. That is no longer so. Codex and Pi take a message during a turn over ACP, OpenHands' Agent Server takes a user message in a running conversation, and Claude Code takes one on its standard input. How does an agent say and hear something while it works, without losing what the blackboard gives?

## Decision Drivers

* What one agent knows reaches the other before it has built the wrong thing.
* One owner per fact. A message says something new; it is not a second copy of what the forge, Ploeg or the tracker holds.
* A message never grants anything: no approval, no wider scope, no change of the task or the delivery contract.
* A person can read afterwards what an agent said, what it was told and when.
* Every harness keeps working, also one that takes no message during a turn.
* No new server, and no route from one worker pod to another.

## Considered Options

* **Ploeg carries messages between a Run and the board both ways while it works, and an operator consumer decides who gets one**
* Ploeg passes a message straight on to the Runs it is for
* A message bus or a chat room that agents join
* Agents keep talking only between Runs

## Decision Outcome

Chosen option: "**Ploeg carries messages between a Run and the board both ways while it works, and an operator consumer decides who gets one**". It is off until an installation sets `PLOEG_LIVE_MESSAGES=on` (chart `liveMessages.enabled`), or a Team sets `liveMessages: true` in `config.teams`. A Team's own `true` or `false` counts before the installation's, so that one Team can try it while the others notice nothing.

1. **One exchange.** While its agent works, the worker calls `POST /api/v1/runs/{token}/messages` every ten seconds. The request carries what the agent said and plans; the response what it should be told and was not told yet. ADR-0124's checkpoints stay as they are, except that `before_finish` leaves out what the agent was already told.
2. **What an agent says.** It appends lines to the file `PLOEG_OUTBOX_FILE`: a message with a text and, when it is for one Work Item, its name as the agent was shown it. At most 12 a Run, 2,000 characters each. The worker withholds a line with one of the Run's credentials, ploegd masks keys it recognizes. ploegd stores them in `run_messages` and gives them to operator consumers in the Work Item's detail as `messages`.
3. **What an agent plans.** Before its first edit a writing agent says which files and directories it expects to change. That fills the planned paths of [ADR-0123](0123-dispatch-waits-for-tracker-dependencies-and-an-opt-in-free-premise-check.md), which no worker sent until now. The worker adds the files the Run changed in its checkout, committed or not, which it reads every 30 seconds. A small open model read what others planned and never stated a plan of its own, so the plan does not depend on it.
4. **What an agent is told.** Instructions people left and answers they gave since its briefing, and for a writing Run the other active Work Items that change or plan to change a file it does too, once for each set of files, with how the other changed them. The adapter hands it over between two steps: `_session/steering` for an ACP agent that declares it, a user message in the conversation for `openhands-agent-server`, standard input for `claude-code`. An agent that takes nothing during its turn finds it in the board file at once and is told the rest before it finishes. A writing agent that has changes and said nothing yet is asked once to say what others need to know, when other Work Items are being worked on in its Team or its repository. The prompt asks the same before the work starts, when an agent has nothing to say yet.
5. **What the other changed is shown, not only named.** For a file that two writing Runs of one repository change, ploegd asks both workers for their patch (`editsOf`) and shows each agent the other's: at most five files of 4,000 characters, a newer version at most every ten minutes, without credentials, as quoted data. In the first try with a real model both agents stopped at the warning and went looking for the other's version with `git fetch`, `git rebase` and `git log`. It was on no branch yet, so they went on and wrote the same module twice, with two formats. Asked for its next step at that moment, the model kept its own format in 4 of 4 answers after the warning and moved to the other's in 4 of 4 after the patch ([evidence](../research/2026-12-29-another-agent-changes-the-same-file.md)).
6. **Ploeg passes no message on by itself.** A message reaches another Run only when an operator consumer reads it and leaves it as an instruction with `POST /api/v1/operator/work-items/{id}/notes`. The consumer knows which work belongs together, who may know what, and what a person has to see. Ploeg knows one Work Item at a time. What it shows by itself is what it reads from two checkouts of one repository, which both agents may read.
7. **Who never hears whom.** Versions of one task ([ADR-0215](0215-each-agent-that-builds-a-task-gets-a-work-item-of-its-own-and-they-are-versions-of-one-task.md)) are left out of each other's overlaps and never see each other's patches, and a consumer keeps messages between them back. Runs of one Round still do not observe each other ([ADR-0010](0010-shift-owns-the-item-lease-owns-the-branch.md)): ploegd returns no message of a sibling Run.
8. **A message approves nothing.** The prompt says so, and nothing in Ploeg acts on one.
9. **What is kept.** Each change the agent was told is recorded on its Run as a catch-up with checkpoint `while_working` and delivery `message`, next to ADR-0124's, and its transcript says when. The patches a Run showed are in `run_file_edits`, the newest of each file. Neither messages nor patches are granted to dashboards.

This narrows one line of ADR-0124, "agents never talk to each other". The rest of that record stays: four owners, the version vector, the budgets and the checkpoints.

### Consequences

* Good, because an instruction, an answer or a colleague's message reaches a working agent within seconds instead of at the end.
* Good, because two agents that plan the same file know it before either has edited it.
* Good, because `claude-code` now gets the changes before it finishes in the same session, which ADR-0124 could give to ACP agents only. This holds only with messages on.
* Good, because everything said and told is on the Run and the Work Item, in order.
* Bad, because each message costs model context, and an agent may act on one that does not concern it. The number and length are bounded, and the measurement below decides whether it pays.
* Bad, because `_session/steering` is an extension that ACP has not adopted yet. An agent that stops declaring it falls back to the end of its turn.
* Bad, because a patch another agent wrote is text that may try to steer its reader. It is quoted as data like every other untrusted text, and it comes from work on the same repository that the reader would meet at the merge.
* Bad, because an agent that states no plan is told of an overlap only after it changed the file, up to 40 seconds later.
* Neutral, because without a consumer that passes messages on, an agent's words only reach people.

### Confirmation

* `go test ./pkg/httpapi/ -run TestRunMessages`: what an agent says is on the Work Item once and without a credential; what is left for it is returned until it was told; two writers that plan one file are both told, and shown how the other changed it, without a credential and without its other files; a silent writer with changes is asked once to tell the others; the route and the claim are silent while it is off.
* `go test ./pkg/httpapi/ -run TestRunMessages_FollowWhatTheTeamSays`: a Team's `true` and `false` both win from the installation, in the claim, on the route and in the Work Item's detail.
* `go test ./pkg/worker/ -run TestLiveMessages`: the outbox, the withheld lines, the changed files, the edits that are shown and when, the board file and what is left for the end of the turn.
* `go test ./pkg/harness/...`: each adapter hands a message over during the turn, and gives back one its agent did not take.
* `PLOEG_HARNESS_DELIVERY=1 go test ./pkg/worker/ -run TestHarnessDelivery_AWorkingAgentTalksWithOthers` runs every harness of the agent image against a scripted model that delivers only after it read the answer to what it said. The required job `hostile-repository` runs it.
* `go test ./pkg/harness/ -run TestRunMessages` validates the bodies against `docs/contracts/run-api.v1.schema.json`.

## Pros and Cons of the Options

### Ploeg passes a message straight on to the Runs it is for

* Good, because it needs no consumer.
* Bad, because Ploeg would have to know which work belongs together, for which client it is done and what may be shared, which is the consumer's to know and a person's to set.
* Bad, because a wrong address would hand one client's words to another with nobody in between.

### A message bus or a chat room that agents join

* Good, because it exists: agents that join one report better results on benchmarks where they solve one problem together.
* Bad, because it is another server, with its own accounts and retention, that every worker pod must reach.
* Bad, because everybody hears everything, and every message costs each agent context.

### Agents keep talking only between Runs

* Good, because nothing changes.
* Bad, because what one agent decides reaches the other after it built something else.

## Re-evaluation triggers

* One Epic was built with messages and one like it without. Compare the questions people got, the merge conflicts, the spend and how often a review sent nothing back. Without a difference in the first two, take it out.
* ACP adopts a way to add a message to a running turn, or the agents that declare `_session/steering` stop doing so.
* An agent acts on a message as if it were an approval, or changes its task for one.
* A consumer needs Runs of one Round, or versions of one task, to hear each other.

## More Information

* 2026-12-29: the owner chose to build it and to measure it on one Epic. This record waits for the owner's acceptance.
* The steering extension: <https://github.com/agentclientprotocol/agent-client-protocol/pull/1261>.
* Code: [`pkg/worker/live_messages.go`](../../pkg/worker/live_messages.go), [`pkg/harness/inbox.go`](../../pkg/harness/inbox.go), [`pkg/httpapi/run_messages.go`](../../pkg/httpapi/run_messages.go), [`pkg/store/run_messages.go`](../../pkg/store/run_messages.go).
