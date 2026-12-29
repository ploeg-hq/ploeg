---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A choice for a Role also carries the instructions, skills, tools and limits of the consumer's agent

## Context and Problem Statement

A person can choose a Harness and a model for each Role of a Work Item ([ADR-0216](0216-an-admission-or-a-tracker-binding-may-choose-a-harness-and-a-model-for-each-role.md)). On 2026-12-29 the owner asked for more: an agent people make themselves, out of a Harness, a model, skills, tools, an instruction and limits, which they then put on a step of the work. ADR-0216 names that wish as its first reason to look again.

Everything else such an agent has, belongs to the Team's Role today: its spend cap is in the plan, its tools and skills are attached to the Role ([ADR-0199](0199-mcp-servers-and-skill-sources-are-registered-per-tenant-attached-to-a-teams-roles-by-id-and-reached-only-through-the-credential-gateway.md)), the time limit is the worker's, and an instruction is part of the Team's charter. Two agents on the same Role therefore differ in Harness and model alone.

What does Ploeg have to know of a person's agent, and where does that agent live?

## Decision Drivers

* A Team decides what a Role may reach and spend. A person's agent stays within that.
* What a person chose holds, or they are told why not.
* A Work Item says by itself how its Runs worked, also after the agent was changed or removed.
* A person's own words are content. They do not get into dashboards, the audit log or events.
* Consumers differ. One has a library of agents, another a form with two fields.

## Considered Options

* **The consumer keeps the agent, and a choice for a Role carries what the agent brings**
* Ploeg stores named agents with versions, and a choice names one by id
* Only Teams and Roles carry these settings, and a person makes a runtime Team per agent

## Decision Outcome

Chosen option: "**the consumer keeps the agent, and a choice for a Role carries what the agent brings**", because the Work Item then holds everything its Runs need, and Ploeg gets no second place that grants access.

1. **The request.** An entry in `roles` can also carry `agent`, `instructions`, `skills`, `tools`, `maxBudgetUsd` and `maxMinutes`. It names at least one thing besides the Role. The rest of ADR-0216 holds: precedence, refusal, storage with the Work Item, and what keeps the choice.
2. **`agent`** is a `ref` and a `name` from the consumer. Ploeg shows the name and gives the ref back as it got it. Neither changes what a Run does, so a consumer can count results per agent and per version of an agent. A Run keeps the agent it was started with in `agent_runs.chosen_agent`, and every read of a Run gives it as `agent`, because the choice on a tracker's Work Item can change between two attempts.
3. **`instructions`** is a person's text for every Run of the Role, at most 4000 characters. The prompt carries it in an untrusted frame of its own ([ADR-0170](0170-tracker-and-forge-text-enters-the-prompt-in-an-untrusted-frame-it-cannot-close.md)), says that a person asks the Role to work by it, and that it adds no work and does not change the delivery contract. Keys in it are masked.
4. **`skills` and `tools`** name what the Role keeps of the skill sources and MCP servers it was given. An empty list keeps none, a missing one keeps all. What the Role was not given is refused with 422 `skill_not_offered` or `tool_not_offered`. A choice never adds a tool, a skill or a write permission. Ploeg applies the list whenever it says what a Run gets, also towards the credential gateway, so what an installation removes later is gone for the agent too.
5. **`maxBudgetUsd` and `maxMinutes`** only lower. More than the Role's cap is refused with 422 `role_budget_above_cap`, and when a plan later gets a lower cap, the lower one holds. The time limit reaches the worker with the claim, which stops the Harness at that limit or at its own, whichever comes first.
6. **What the Teams read tells.** Each Role gives its first `round` in the plan, `writes`, `maxBudgetUsd`, and the `skills` and `tools` it was given with what is in them. A consumer that sees these fields knows that this Ploeg takes the new parts.
7. **Where the instructions are kept.** In `work_items.role_instructions` and `tracker_bindings.role_instructions`, next to `role_choices` and outside it, because dashboards may read `role_choices`. They are left out of audit details.

### Consequences

* Good, because an agent on a step differs in all the ways a person can set, without a new right in Ploeg.
* Good, because every Work Item tells what its Runs were asked, so results of an earlier version of an agent stay readable.
* Bad, because changing an agent does not change work that was admitted with it. A consumer has to say so, and to write its tracker bindings again.
* Bad, because a person can only choose from what the Team's Roles were given. Giving a Role a new tool stays a separate step.
* Neutral, because two consumers can use the same `ref` for different agents. A ref means something only next to the consumer that admitted the work.
* Bad, because a worker from a release before this one runs the work without the instructions and the time limit. It ignores what it does not know in a claim. During an upgrade that lasts until the workers are replaced.
* A Run that a client carries itself gets the instructions, the skills and tools, and the lower cap. Nothing stops it at `maxMinutes`, because no worker of Ploeg's runs it.

### Confirmation

* `go test ./pkg/store/`, `role_choices_test.go`: a claim gives the choice for its Role, with the lower of the two caps, and a Run keeps its agent when the choice changes later.
* `go test ./pkg/httpapi/`, `role_choices_test.go` and `run_tools_test.go`: admission, binding and Teams read against the published schema, each refusal, no instructions in the audit log, and a Run and its credential gateway that get only what was kept.
* `go test ./pkg/taskprompt/`, `instructions_test.go`: the frame holds against text that tries to close it, and a key does not reach the prompt.
* `go test ./pkg/worker/`, `run_limits_test.go`: the lower of the two time limits reaches the prompt and the watchdog.
* The observer grant tests in `pkg/store` fail when a dashboard can read either instructions column.

## Pros and Cons of the Options

### Ploeg stores named agents

* Good, because a change to an agent reaches every binding at once.
* Good, because every consumer sees the same agents.
* Bad, because it needs rights, versions, a lifecycle and screens of its own in Ploeg, and still a copy on each Work Item to know how an old Run worked.
* Bad, because Ploeg would hold a second entity that decides what a Run reaches, beside Teams and their Roles.

### A runtime Team per agent

* Good, because nothing new is needed.
* Bad, because a Team is a set of Roles with members, bindings and caps. One reviewer with another instruction would be a whole Team.

## Re-evaluation triggers

* A second consumer needs the same agents as the first.
* A person wants an agent to have a tool, a skill or a right its Role was not given.
* An agent must hand over to another agent when it gets stuck or runs out of its limit.
* A change to an agent has to reach work that is already admitted.

## More Information

* 2026-12-29: the owner approved a concept in which people make agents, put them on steps and see how each one does. Built on that request; this record waits for the owner's acceptance.
* 2026-12-29: added that a Run keeps its agent, which counting results per agent needs. The Work Item's choices alone give the wrong agent for an earlier attempt.
* Answers the first two re-evaluation triggers of [ADR-0216](0216-an-admission-or-a-tracker-binding-may-choose-a-harness-and-a-model-for-each-role.md) and leaves its rules in place.
* Code: [`pkg/work/role_choice.go`](../../pkg/work/role_choice.go), [`pkg/store/role_choices.go`](../../pkg/store/role_choices.go), [`pkg/httpapi/role_choices.go`](../../pkg/httpapi/role_choices.go), [`pkg/taskprompt/instructions.go`](../../pkg/taskprompt/instructions.go).
