---
status: accepted
date: 2026-10-18
decision-makers: Ryan Grippeling
supersedes: 0070
review-by: 2027-01-31
---

# A pull request is ready for review only when the forge's CI passed on its head

## Context and Problem Statement

[ADR-0070](0070-a-pull-request-is-ready-for-review-only-when-its-checks-passed-on-the-pushed-commit.md) holds back `awaiting_review` while the worker's own checks did not pass on the pushed commit. It rejected waiting for the forge's CI, because Ploeg could not read it on every forge. The gate in `checksHoldBackReview` therefore reads only the worker's verification. A route without worker checks, or whose worker checks pass while the forge's CI fails, still asks a person to review a pull request with red CI.

That happened on 2026-10-18. A one-line documentation change on homelab-cluster (pull request #784, VIK-2200) reached `awaiting_review` while all seven required checks on its head commit reported `failure`, each with the description "Has been cancelled". CI never finished, and the change was not what broke it. Unfold listed the item under "Ready for your review".

Ploeg now reads the combined commit status at the pull request's head (`pkg/forgefacts.CI`, stored as `store.PullRequestCI`), which is ADR-0070's third re-evaluation trigger. When is a pull request ready for review, and what happens when the forge's CI is red, still running, or was cancelled?

## Decision Drivers

* `awaiting_review` tells a person the work is worth their time. Red or unfinished CI makes that claim false, whichever checks went red.
* The result has to describe the commit a person merges: the pull request's head on the forge.
* A fix round costs money. It should only open when the writer can fix the failure, so a cancelled or infrastructure failure must not open one.
* A repository without CI must keep working.

## Considered Options

* Gate `awaiting_review` on the worker's checks and the forge's CI at the pull request head, sorting failures by cause
* Keep the worker-only gate from ADR-0070 and only show red CI in consumers
* Gate on the forge's CI and treat every red status as the writer's failure

## Decision Outcome

Chosen option: "Gate `awaiting_review` on the worker's checks and the forge's CI at the pull request head, sorting failures by cause", because it is the only option where `awaiting_review` means the merged commit passed CI and no fix round is spent on a failure the writer cannot fix.

1. **The worker's checks.** ADR-0070's rules 1 to 3 stand unchanged. The worker verifies a fresh clone at the pull request's head. A failed or incomplete verification reopens the writing Round while fix rounds and budget last, and otherwise goes to `needs_human`.
2. **The forge's CI.** A Work Item reaches `awaiting_review` only when the combined status at the pull request's head SHA is `success`, or when the forge reports no statuses at all for that commit. The SHA is the one the forge reports for the pull request ([ADR-0059](0059-delivery-facts-come-from-the-forge-never-from-the-agents-outcome.md)), never one an agent reports.
3. **Pending.** While the combined status is `pending`, the Shift does not settle. It waits for CI up to the route's `ci.waitTimeout` (default 60 minutes). On timeout the item goes to `needs_human` with close reason `ci_not_finished`, and the message names the contexts that are still pending.
4. **Failed because of the change.** A context in `failure` or `error` that the provider does not mark as cancelled reopens the writing Round as a fix round, the same way a failed verification does ([ADR-0017](0017-the-review-loop-is-verdict-driven-and-capped.md) caps and budget). The writer's briefing names each failing context with its target URL and, where the forge serves one, the tail of its log. A reviewer's approval does not override it. When the fix loop runs out, the item goes to `needs_human` with the existing cap or budget reason, and the message names the contexts.
5. **Cancelled or infrastructure.** A context is not the writer's to fix when the provider reports it cancelled (on Forgejo, `failure` with the description "Has been cancelled"; on GitHub, a check run with conclusion `cancelled`), or when the same context is also failing on the pull request's base commit. Ploeg asks the forge to re-run CI on the head once and goes back to rule 3. If the result is still not `success` and no context is the writer's to fix, the item goes to `needs_human` with close reason `ci_not_passed`, naming the contexts and why each was not sent to the writer. That path spends no fix round.
6. **After the hand-off.** When the head CI of an item already in `awaiting_review` stops being `success` (a later push, a re-run, a refreshed fact), the item leaves `awaiting_review` under rules 3 to 5. It reaches `needs_human` only after those rules have run, never by re-dispatching on its own.
7. **What consumers read.** The close reason and its message name the CI contexts. Consumers such as Unfold show an item whose head CI is not `success` as not ready for review, even before this is implemented.

Implementation is tracked as VIK-2209. Until it ships, rule 7 is the only part in effect, and ADR-0070's worker gate remains the only gate.

### Consequences

* Good, because a pull request in `awaiting_review` passed CI on the commit a person merges.
* Good, because a cancelled run or a red base branch costs one CI re-run, not a model-paid fix round.
* Good, because the writer's fix round now gets the forge's failing checks, not only the worker's.
* Bad, because a Shift on a slow CI stays open longer and holds its budget while it waits. The wait timeout bounds that.
* Bad, because ploegd now needs a re-run call per supported forge, and a provider that cannot re-run sends cancelled CI straight to `needs_human`.
* Bad, because cancellation is recognized from a forge-specific description on Forgejo. A Forgejo release that changes the wording turns cancelled runs into writer failures until the provider is updated.

### Confirmation

Once VIK-2209 ships, `go test ./pkg/shiftengine/ ./pkg/store/ ./pkg/provider/...` in CI (`mise run verify`):

* `TestRedForgeCIOpensAFixRound`, `TestCancelledForgeCIReRunsOnceThenNeedsAPerson`, `TestFailingBaseContextIsNotTheWritersToFix`, `TestPendingForgeCIHoldsTheShiftUntilTheTimeout`, `TestGreenForgeCIAwaitsReview` and `TestNoForgeStatusesAwaitReview` in `pkg/shiftengine/forge_ci_gate_test.go`;
* `TestAnAwaitingReviewItemWhoseCIWentRedLeavesReview` in `pkg/store/forge_ci_gate_test.go`;
* the Forgejo and GitHub provider tests that classify a cancelled context.

ADR-0070's confirmation tests keep passing. In production, `ploeg_awaiting_review_with_unsuccessful_ci` (the number of `awaiting_review` items whose head CI is not `success`) stays at 0.

## Pros and Cons of the Options

### Keep the worker-only gate and only show red CI in consumers

* Good, because nothing changes in ploegd.
* Bad, because `awaiting_review` keeps asking a person to review red CI, and every consumer has to work around it.

### Gate on the forge's CI and treat every red status as the writer's failure

* Good, because it is the simplest rule.
* Bad, because a cancelled run or a red base branch pays for fix rounds the writer cannot win, then reaches a person anyway, later and at greater cost.

## Re-evaluation triggers

* Forgejo exposes a distinct `cancelled` commit status state or a job-level API, so cancellation no longer has to be recognized from a description.
* A route's CI regularly takes longer than its wait timeout, so more than five Work Items a month close as `ci_not_finished`.
* More than five Work Items a month close as `ci_not_passed` because the base branch was red. That calls for gating dispatch on a green base instead.
* A route needs its pull requests reviewed while its CI cannot run.

## More Information

* Supersedes [ADR-0070](0070-a-pull-request-is-ready-for-review-only-when-its-checks-passed-on-the-pushed-commit.md), whose worker verification rules this keeps.
* [ADR-0017](0017-the-review-loop-is-verdict-driven-and-capped.md) is the fix loop, [ADR-0059](0059-delivery-facts-come-from-the-forge-never-from-the-agents-outcome.md) supplies the head commit.
* Board: VIK-2209 (implementation), VIK-2200 (the Work Item that showed the gap).
* 2026-10-18, implementation (VIK-2209): the gate is `gateOnForgeCI` in `pkg/shiftengine/forge_ci_gate.go`. A held Shift stays open and the sweeper's next evaluation reads the CI again; its wait and its one re-run are kept per Shift and head commit in `forge_ci_gates`, so a new head starts both again. Rule 6 runs in the review reconcile (`ReviewWatch.gateOnForgeCI` in `pkg/shiftengine/review.go`). Where the build departs from the text above: only the GitHub provider can re-run CI (the failed and cancelled jobs of the commit's workflow runs), so Forgejo and GitLab take rule 5's no-re-run path straight to `ci_not_passed`; the writer's briefing names each failing check with its target URL and no log tail, because no provider serves one; under rule 6 a check the writer could fix also ends at `ci_not_passed`, because the Shift that wrote the pull request has closed and no fix round can run without a new dispatch; a Work Item that reads a pull request someone else opened ([ADR-0109](0109-a-pull-request-someone-else-opened-is-read-by-a-team-on-the-pull-request.md)) is not gated, since nothing of Ploeg's can fix its CI. The base commit is the one each forge names for the pull request: `base.sha` on Forgejo and GitHub, `diff_refs.base_sha` on GitLab, whose provider marks a `canceled` job cancelled.
* 2026-12-24: made precise whose failure rule 4 means. A failing check on a head that a person pushed reopens no writing Round, because an agent that has to make CI pass may undo what that person was working on; the Shift closes `ci_not_passed` and the message says that whoever pushed the commit can finish it. A person who only rebased the pull request pushed nothing of their own. The worker reports `headByOther` in its delivery record when the head came from none of the Run's pushes.
* 2026-12-24: a GitLab pipeline that failed before it created a job leaves no commit status, so the gate read it as a repository without CI and handed the pull request to review with a red pipeline. The GitLab provider now reads the newest pipeline of a commit without statuses and reports a failed one as a failing check that never started. Such a check is the writer's to fix when the pull request changes the CI configuration. Otherwise the forge refused the account that pushed, and it follows rule 5 like a cancelled check: no fix round, and a wait for someone to start it in the forge ([ADR-0189](0189-a-forge-that-cannot-re-run-ci-waits-for-a-person-and-a-ci-parked-item-follows-its-pr.md)).
* 2026-12-24: made precise when rule 4's loop ends. A writer that is asked to fix CI and changes nothing, because it reports stuck or says that no change is needed while the check still fails, would be asked again about the same commit until the cap, with a review of the same diff after each attempt. The Shift now closes `ci_not_passed` after that writer, and the message carries what it said. The Work Item then follows its pull request ([ADR-0189](0189-a-forge-that-cannot-re-run-ci-waits-for-a-person-and-a-ci-parked-item-follows-its-pr.md)): an outage that ends and a check that someone runs again return it to review.
* 2026-12-25: a review bot that reports a commit status of its own hid such a pipeline: the commit then had one passing status, so the gate read it as green and handed the pull request to review although no test had run. GitLab keeps those statuses in a pipeline with the source `external`. The provider now looks for the newest pipeline of GitLab CI itself whenever everything that reported passed, and reports it as a check that never started when it failed and none of the statuses comes from a GitLab CI job.
* 2026-12-25: rule 4 ran only after the review, so a Team whose workers were busy paid for the review of a commit whose CI had been red for minutes, and then for a second one after the repair. The sweeper now also reads the CI of a pull request whose review Round no worker has claimed. When a check failed because of the change, the fix round opens in place of that Round (`fixRedCIBeforeReview` in `pkg/shiftengine/forge_ci_gate.go`). CI that still runs holds no review back, and a claimed review is never stopped.
* 2026-12-25: made precise what a fix round of rule 4 is for. On a GitLab 19.7 a person ran a flaky job again while the fix round waited for a worker. CI passed, and minutes later the agent was still told to fix the job, with the log of the failed attempt. The sweeper now reads CI again for such a round until a worker claims it. When CI passes, it takes the round back (`withdrawRepairOfPassedCI` in `pkg/shiftengine/forge_ci_gate.go`, `TestARepairWaitingForAWorkerIsTakenBackOnceCIPasses`): the Shift closes as it would have with green CI, or the review that the repair replaced opens. A claimed round goes on, and so does one whose checks run again.
* 2026-12-29: made precise when a fix round of rule 4 opens. The text named the check that failed but not what happens to the checks that still run, and the build opened the round at the first failure. In one Work Item static analysis failed minutes before the style check and the tests did, so the writer was told of one fault out of three, and the cap ended the Shift before the other two had a round. Fix rounds are capped, so the round now waits until no other check of that commit runs, or until rule 3's `ci.waitTimeout` has passed since the gate first waited for that commit, and then names every check that failed (`awaitsOtherChecks` in `pkg/shiftengine/forge_ci_gate.go`, `TestAFixRoundWaitsUntilEveryCheckReportedAndNamesAllThatFailed`). It holds for each way such a round opens: after an approval, together with a reviewer's findings, and in place of a review that no worker claimed. That review can be claimed while the other checks run, which costs a review of a commit that has to change and not a fix round. Nothing waits where no fix round follows: a commit a person pushed, a spent cap or budget, and an item already handed to review (rule 6). A reviewer's findings do not wait for CI in which nothing failed yet. A check that GitLab skips because an earlier stage failed is not run at all, so its faults still show only on the next commit.
