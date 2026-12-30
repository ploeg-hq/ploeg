---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A Run records the skills, tools and instructions its agent was given

## Context and Problem Statement

A Run records its Harness, model and agent ([ADR-0091](0091-each-run-records-the-model-harness-plan-and-ploegd-version-it-was-configured-with.md), [ADR-0097](0097-a-run-records-its-harness-version-and-the-teams-read-shows-each-roles-harness-and-model.md), [ADR-0218](0218-a-choice-for-a-role-also-carries-the-instructions-skills-tools-and-limits-of-the-consumers-agent.md)). It does not record which skills and tools that agent had. On 2026-12-30 the owner asked to see, for each agent on a task, what the Run was done with: "which skills were in it, and everything else".

A consumer cannot work that out afterwards. The agent's own settings leave most of it out: Ploeg adds skills of its own, a Team grants skill sources and MCP servers per Role, plugins bring skills, and the repository ships more. What a Role is granted today is also not what it was granted when the Run started. Only the worker sees all of it together, at the moment it starts the agent.

What does a Run record about what its agent was given, and who says so?

## Decision Drivers

* What people read is what this Run had, not what a Run would get today.
* It never claims more than the worker knows. A skill the harness does not load is not named.
* A record never stops a Run or changes its Outcome.
* No text of a skill or an instruction file leaves the Run: names, places and digests are enough.

## Considered Options

* **The worker reports what it gave the agent when the prompt starts, and ploegd keeps the first report**
* ploegd writes down what the Role is granted when the Run is claimed
* The transcript says which skills the agent opened

## Decision Outcome

Chosen option: "**the worker reports what it gave the agent when the prompt starts, and ploegd keeps the first report**", because the worker installs the skills, connects the tools and holds the clone.

1. **The report.** The `prompt_started` checkpoint carries `equipment`: `skills`, `tools`, `plugins` and `instructions`. ploegd stores the first one on the Run (`agent_runs.equipment`, migration 0124).
2. **Skills.** Each has a `name` and a `source`: `ploeg`, `registry` ([ADR-0199](0199-mcp-servers-and-skill-sources-are-registered-per-tenant-attached-to-a-teams-roles-by-id-and-reached-only-through-the-credential-gateway.md)), `plugin` ([ADR-0139](0139-a-team-declares-claude-code-plugins-pinned-to-a-commit-whose-hooks-run-guarded-with-only-their-declared-environment.md)) or `repository`. `from` names the skill source, the plugin or the directory. `digest` tells two versions of one skill apart. A bundle that could not be installed is not there.
3. **The repository's own.** The worker names a skill or a root instruction file of the clone only where the harness loads it by itself. `TestHarnessDelivery` shows for each harness that it does. For a program of the Team's own, and for a profile whose configuration a Team replaced, Ploeg does not know, so it names none. The rules in `.claude/rules` are named for every harness, because the prompt lists them for one that does not load them.
4. **Tools.** The MCP servers the agent was connected to: a registered server by its key, and each access group of the model gateway ([ADR-0078](0078-runs-reach-read-only-mcp-tools-only-through-the-gateway-bounded-by-a-litellm-team.md)). The harness's own tools are not listed.
5. **Bounds.** At most 200 skills, 100 tools, 50 plugins and 200 instruction files, each text at most 256 bytes. What does not fit is left out and counted in `omitted`.
6. **The reads.** A Run's detail, a Work Item's detail and its facts carry `equipment`. The Run list does not, because it would make a page of Runs many times larger. It is absent when unknown: before the prompt starts, from an older worker, and for `claude-environment`, whose agent works on another machine.

It says what the agent was offered. It does not say that the agent opened a skill or called a tool; the transcript shows that.

### Consequences

* Good, because a person sees with what a result was made, also after the Team changed its settings.
* Good, because two Runs of one agent can be told apart when a skill changed between them.
* Bad, because the names of a private repository's skills and rules are now in ploegd's database. The operator API shows them to a consumer of that Team, which can read the repository's work already.
* Bad, because `ReadsFromRepository` has to follow what each harness loads. The delivery check in CI fails when the record and the model's own request differ.
* Neutral, because dashboards do not get the column.

### Confirmation

* `go test ./pkg/worker/`, `equipment_test.go`: what is named per harness, a Run with plugins, and one Run with skills from Ploeg, the registry and the repository.
* `TestHarnessDelivery_TheModelGetsTheRepositorysSkillsAndRules`, in the required CI job `hostile-repository`: for each harness the recorded skill and rule are ones the model was offered.
* `go test ./pkg/store/ ./pkg/httpapi/`, `run_equipment_test.go`: the first report stands, and the reads against the published schema.
* `go test ./pkg/harness/`, `contract_test.go`: the checkpoint against its schema.

## Pros and Cons of the Options

### ploegd writes down what the Role is granted when the Run is claimed

* Good, because it needs nothing from the worker.
* Bad, because it misses the repository's skills, the plugins and Ploeg's own skills.
* Bad, because it names a skill bundle that the worker could not install.

### The transcript says which skills the agent opened

* Good, because it shows use, which matters more than an offer.
* Bad, because harnesses name a skill in different ways or not at all, a transcript is bounded and can be off, and it says nothing about what was there and stayed closed.

## Re-evaluation triggers

* People ask which of the skills an agent opened, and read the offer as use.
* A harness reports its own list of loaded skills and tools over a published protocol.
* More than one in ten Runs reaches a bound, so `omitted` is not zero.

## More Information

* 2026-12-30: built on the owner's request; this record waits for the owner's acceptance.
* Code: [`pkg/worker/equipment.go`](../../pkg/worker/equipment.go), [`pkg/work/equipment.go`](../../pkg/work/equipment.go), [`pkg/store/run_equipment.go`](../../pkg/store/run_equipment.go).
