---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# Ploeg keeps every tool call of a Run without its text, and says why a failed one failed

## Context and Problem Statement

Ploeg builds the images its agents run in, so it answers for them. On 2026-12-30 the owner opened a Run and found an agent that called `python3`, which its image did not have, a harness that refused its own model's tool call because of one extra field, and skills nobody expected. Nothing had pointed at any of it. The owner asked for one view of the agents Ploeg supports, readable over MCP and in Grafana: "that we can read this kind of thing with it".

The transcript ([ADR-0090](0090-a-runs-agent-session-is-kept-as-a-bounded-redacted-transcript.md)) holds all of this, one Run at a time and as text. Dashboards may not read it ([read access](../how-to/give-dashboards-read-access.md)), and text cannot be counted. `usage.toolCallsByKind` counts calls and says nothing about what went wrong. Harnesses also tell it in different ways: an exit code stands in the first line, the last line, a field of the protocol or a field of the agent's own, and a program that is not there is a failed call for one harness and a completed one for the next.

How can people and dashboards see what goes wrong in the tool calls of every agent, without seeing what the agents wrote?

## Decision Drivers

* One measure for every harness, so agents can be compared.
* No text of an agent, a repository or a person reaches a dashboard.
* It works for the Runs that already happened.
* It never slows or stops a Run.

## Considered Options

* **ploegd derives a row per tool call from the stored transcript, with the reason from a fixed list**
* The worker counts failures and reports them with the outcome
* Dashboards read the transcript

## Decision Outcome

Chosen option: "**ploegd derives a row per tool call from the stored transcript, with the reason from a fixed list**", because the transcript already passes through one place for every harness, and because a better reading then also applies to Runs of last month.

1. **The rows.** `run_tool_calls` (migration 0132) has per call: when it began and ended, the harness's name for the tool, its kind, the program a command ran, the skill it opened, status, exit code, size of the output, `missing_program`, and `failure`.
2. **No text.** A program is a name on Ploeg's list, else `other`. A tool and a skill are names of bounded characters. Nothing else of a command or its output is kept.
3. **The reason.** `failure` is one of `unknown_tool`, `invalid_arguments`, `edit_mismatch`, `command_not_found`, `no_route`, `timed_out`, `denied`, `missing_file`, `nonzero_exit` and `other`. It is read from the start and the end of the output of a call that failed, or whose command ended with another code than 0. `nonzero_exit` alone is no fault of the agent: a search that finds nothing ends that way.
4. **A missing program counts even when the command ended well**, as in a pipe, in `missing_program`. That list is what an image lacks.
5. **Who derives it.** ploegd, every 20 seconds, for Runs whose transcript grew. `transcript.CallReader` is the version of the reading. Raising it makes ploegd read the transcripts it has again, newest first.
6. **What the worker adds.** A transcript entry carries, when the harness says them, the tool's name (`tool`), the exit code (`exitCode`), how long the call worked (`tookMs`) and the size of an output that was cut (`size`). An older worker leaves them out, and ploegd reads what it can from the text.
7. **The reads.** `GET /api/v1/operator/runs/{id}/tool-calls` for one Run and `GET /api/v1/operator/agents` for how each agent did in a window. Neither needs `readContent`. In `ploeg-mcp` these are `ploeg_run_steps`, which adds what was run and answered for a consumer that may read content, and `ploeg_agents`.
8. **Dashboards** read the table without `call_id`, and two views, `run_offered_skills` and `run_offered_tools`, that show what [ADR-0225](0225-a-run-records-the-skills-tools-and-instructions-its-agent-was-given.md) recorded. Offered against opened is now a query. A third view, `run_facts`, has one row per Run with the figures every dashboard counts with, so two of them cannot disagree about when a Run finished or what an agent read.
9. **The chart ships seven dashboards** (`monitoring.grafanaDashboards`, off by default), generated from `internal/dashboards`: versions and results, what goes wrong, where the time goes, what the model reads, skills and tools, two agents side by side, and one Run. They live beside the schema they read, so one release changes both.

### Consequences

* Good, because a question such as "which programs do agents miss" is one query over every harness.
* Good, because it showed two faults at once: the output of a command never reached the transcript for `codex` and `pi`, and `openhands-agent-server` left out the exit code.
* Bad, because the reason is read from text. An output that mentions an error it handled can be counted under that error. Only the first and last 768 bytes are read, which keeps a long test report out of it.
* Bad, because the names of a private repository's skills reach dashboards. They are names, and whoever reads the dashboards sees repository names there already.
* Neutral, because a Run without a transcript (`PLOEG_RUN_TRANSCRIPTS=off`) has no rows.

### Confirmation

* `TestHarnessDelivery_ACommandThatDoesNotExistIsRecordedAsThat`: every qualified harness, as the real program, runs a command that does not exist and then one that works. Both must be recorded alike for all of them.
* `go test ./pkg/transcript/`, `call_test.go`: the reasons, the programs and the skills, in the words each harness uses.
* `go test ./pkg/store/`, `run_tool_calls_test.go` and `observer_role_test.go`: a growing transcript, a newer reader, and that dashboards read the rows and never the text.
* `go test ./internal/dashboards/`: every query of every dashboard, as `ploeg_observer`, on the current schema with invented Runs, within ten seconds, and the shipped files equal to what the code makes. `scripts/test-chart-dashboards.sh` checks what the chart renders.
* `go test ./pkg/httpapi/ ./cmd/ploeg-mcp/`: the reads against the published schema, within a consumer's Teams.

## Pros and Cons of the Options

### The worker counts failures and reports them with the outcome

* Good, because the counts cost nothing to read.
* Bad, because a Run that dies reports nothing, and that is the Run one wants to understand.
* Bad, because a better reading only helps from the next worker image on.

### Dashboards read the transcript

* Good, because nothing new has to be stored.
* Bad, because everybody with a dashboard then reads what agents wrote about private repositories.
* Bad, because each panel would have to know how nine harnesses write an exit code.

## Re-evaluation triggers

* `other` is more than one in five failures of a harness, so the list no longer says enough.
* A harness reports the reason of a failed call over a published protocol.
* `run_tool_calls` grows past ten million rows, or a dashboard over 30 days takes more than five seconds.

## More Information

* 2026-12-30: built on the owner's request; this record waits for the owner's acceptance.
* Code: [`pkg/transcript/call.go`](../../pkg/transcript/call.go), [`pkg/store/run_tool_calls.go`](../../pkg/store/run_tool_calls.go), [`pkg/store/operator_agents.go`](../../pkg/store/operator_agents.go), [`cmd/ploeg-mcp/steps.go`](../../cmd/ploeg-mcp/steps.go), [`internal/dashboards`](../../internal/dashboards).
* [See how agents do in Grafana](../how-to/see-how-agents-do-in-grafana.md).
