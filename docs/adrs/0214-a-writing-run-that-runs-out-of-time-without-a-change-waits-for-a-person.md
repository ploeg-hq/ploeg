---
status: accepted
date: 2026-12-26
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A writing Run that runs out of time without a change waits for a person

## Context and Problem Statement

A writing Run spent its whole time limit reading. It needed a fact it could not look up inside its sandbox, which had no vendored dependencies and no internet. It changed no file. [ADR-0019](0019-a-failed-writing-run-reopens-its-round.md) re-opened its Round, and the second Run got the same brief, met the same gap and had to be stopped by hand. The model was self-hosted and reported no cost, so no budget would have stopped either Run. Without that person, a third Run would have followed.

The code gave the engine nothing to decide on:

* `PLOEG_HARNESS_TIMEOUT` ended a Run as `failed` with `timeout`, but the ACP adapter's own prompt limit ended it with `agent_error`, the reason a crash has.
* Neither said whether the Run had changed anything. The worker compares a writer's checkout with its starting commit, but only for a Run that ended by itself.
* A retry in the same Round is not told about the attempt before it. The briefing holds earlier Rounds only. The worker's stop note ([ADR-0122](0122-every-note-carries-its-provenance-untrusted-text-is-quoted-and-a-wider-level-needs-evidence-or-a-person.md)) says it, but only where Work Item Notes are on, which is not the default, and it does not add the missing fact.

What does Ploeg do with a writing Run that reached its time limit and changed nothing?

## Decision Drivers

* A retry helps when something about the attempt was bad luck. A Run that worked until its limit and has nothing to show gives the next Run the same task from the same commit.
* No budget stops a Run on a model without a price, so each retry can cost the full time limit.
* R2: an evicted pod, a lost Lease or a model that is down should not need a person.
* A stopped Run that pushed a step is worth retrying: the next Run continues from it ([ADR-0133](0133-a-run-is-told-its-limits-at-the-start-and-its-own-status-on-every-model-call.md)).
* The smallest change that does it.

## Considered Options

* **End such a Run `stuck`, which waits for a person at once**
* Retry once, with the earlier Run's last steps and open question in the brief
* Keep the retries and warn after the first timeout
* A failure reason and close reason of its own, as `shared_budget_spent` has

## Decision Outcome

Chosen option: "**end such a Run `stuck`, which waits for a person at once**". `stuck` already means that a person is needed and no retry fixes it (R4), on every dispatch path. The ACP adapter already ends a Run that used up its turns this way, for the same reason.

1. **When.** The worker turns a writing Run's `failed` with `timeout` into `stuck` when the Run's branch on the forge did not move, and its checkout holds no new commit and no changed or untracked file. Files the repository ignores do not count.
2. **What stays a retry.** Every other timeout: with a pushed step, a local commit or an edited file, or when the worker could not read the forge or the checkout and so does not know. A `claude-environment` Run also keeps its retry, because its checkout is on the runner.
3. **One reason for a time limit.** The ACP prompt limit now ends a Run with `timeout`, as `PLOEG_HARNESS_TIMEOUT` does. The idle watchdog keeps `agent_error` on ACP and `idle` elsewhere, and its retries: a silent process says nothing about the task.
4. **A model that is down stays infrastructure.** When the Run's last model call failed at the gateway or the provider, or the model had been silent for five minutes, either time limit ends the Run `infra_llm`. It is then retried under the infrastructure budget with its backoff ([ADR-0021](0021-infra-failures-and-agent-failures-get-separate-retry-budgets.md)).
5. **What the person reads.** The stuck reason says that the agent used all its time without changing a file, asks for what was missing, and ends with the agent's last words. The Run keeps `failure_reason = timeout`.

Reading Runs are unchanged ([ADR-0043](0043-a-failed-reading-run-is-retried-and-a-missing-review-closes-review-failed.md)). This refines ADR-0019 and ADR-0021 and replaces neither.

### Consequences

* Good, because a task that lacks a fact costs one Run instead of three, and the person reads what the agent was looking for.
* Good, because it adds no enum value, migration, setting or engine rule.
* Bad, because a Run that was only slow, on a loaded model for example, gets no second attempt by itself. A person assigns the task again.
* Bad, because one scratch file in the checkout is enough to be retried. Accepted: the worker cannot tell scratch from work.
* Bad, because `PloegRunsIdleKilled` counts `failed` Runs, so it no longer sees these. The parked Work Item and its reason take its place.
* Neutral, because the Shift closes as `run stuck: <role> round <n>`. `outcome = 'stuck'` with `failure_reason = 'timeout'` finds these Runs.

### Confirmation

`go test ./pkg/worker/`:

* `TestWriterOutOfTimeWithoutAChangeWaitsForAPerson` runs an ACP agent against a git forge into each of the two limits, on a new branch and on one an earlier attempt left.
* `TestWriterOutOfTimeWithAChangeIsTriedAgain` covers an uncommitted edit, a local commit and a pushed step, and `TestWriterOutOfTimeIsTriedAgainWhenTheForgeCannotSayWhatItDelivered` an unreadable forge.
* `TestOnlyACheckoutTheWorkerCanSeeShowsThatNothingChanged` covers the retry a `claude-environment` Run keeps.
* `TestAHarnessOutOfTimeBecauseTheModelIsDownIsNotBlamed` covers a model that is down at each limit.

`go test ./pkg/harness/adapters/acp/` pins `timeout` for the prompt limit and `agent_error` for the idle watchdog, in `TestBuild_StopReasonMatrix` and `TestRun_HungAgentNamesTheWatchdogThatStoppedIt`.

`go test ./pkg/harness/adapters/agentserver/` pins that a stopped conversation leaves the agent's last words, in `TestRun_AStoppedAgentLeavesItsLastWords`.

`go test ./pkg/shiftengine/` already pins that a stuck writer closes its Shift for a person: `TestStuckWriterWithoutAPullRequest_SaysItIsStuck`.

## Pros and Cons of the Options

### Retry once, with the earlier Run's last steps and open question in the brief

* Good, because an agent that only read too long could finish on the second try.
* Bad, because a fact the sandbox does not hold is still missing, so the second Run costs another full limit.
* Bad, because it needs a new part of the briefing and a third attempt limit next to `MaxRunAttempts` and `MaxInfraFailures`.

### Keep the retries and warn after the first timeout

* Good, because nothing changes for a Run that would have succeeded on a retry.
* Bad, because it depends on someone reading the warning and stopping the next Run, which is what this record removes.

### A failure reason and close reason of its own

* Good, because it can be found by one value and gets its own sentence on the task.
* Bad, because it changes the outcome contract, the metrics, their docs and the engine, and an older ploegd refuses the new value.

## Re-evaluation triggers

* People assign such a task again unchanged, and it then succeeds, more than twice in a month. The first Run was slow, not lost, and one retry is worth its cost.
* Runs that time out with only scratch files in their checkout use up `MaxRunAttempts` more than once in a month.
* The status line of ADR-0133 is built, so an agent hears during its Run that its time is running out.
* A supported Harness can continue a stopped session, so a retry no longer starts from nothing.

## More Information

* 2026-12-26: decided by the owner, who chose parking at once over one retry with context and over a warning, both the forge and the checkout as the test for "no change", and `stuck` with `timeout` over a new reason.
* Refines [ADR-0019](0019-a-failed-writing-run-reopens-its-round.md) and [ADR-0021](0021-infra-failures-and-agent-failures-get-separate-retry-budgets.md).
* Code: `parkUnchangedTimeout` in `pkg/worker/unpublished.go`, `watchdogFire.failure` in `pkg/harness/adapters/acp/outcome.go` and `blameModelFailure` in `pkg/worker/modeloutage.go`.
