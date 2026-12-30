# shift-orchestration Specification

## Purpose
How ploegd drives a Shift through its Team's plan: one live Shift per queued
Work Item, Rounds that advance only when all their Runs have finished, a failed
Run that re-opens its Round, closing on plan exhaustion or a terminal
Outcome, and parking the Work Item when the budget pool runs out. Archived from
the change `2026-07-29-run-multi-agent-shifts`.
## Requirements
### Requirement: A queued Work Item gets exactly one live Shift

When a Work Item enters `queued`, ploegd SHALL open a Shift for the Team that
owns it, carrying the branch, the budget pool and round zero. Two Teams SHALL
never hold a live Shift on the same Work Item (R1 in its Shift form).

#### Scenario: First assignment opens a Shift

- **WHEN** an assignment webhook queues a Work Item for team `bronze`
- **THEN** a Shift exists for that item with `round = 0` and `closed_at` null
- **AND** its branch is derived from the item, not from Team config

#### Scenario: A second Team cannot open a competing Shift

- **GIVEN** a live Shift on Work Item 42
- **WHEN** another Team attempts to open one on the same item
- **THEN** the attempt fails at the database, not in application code

#### Scenario: A plan-less Team behaves exactly as today

- **GIVEN** a Team with no configured plan
- **WHEN** its Work Item is queued
- **THEN** one Round with one writing Role is opened
- **AND** the observable behaviour is identical to the pre-Shift dispatch path

### Requirement: Rounds advance only when every Run in them has finished

ploegd SHALL open the next Round only when the current Round has no Run in
`pending` or `running`. Advancement SHALL be derived from Run state, never
reported by an agent (R2 — the pipeline must not depend on an agent behaving
well).

#### Scenario: A Round with one live reader does not advance

- **GIVEN** a Round of three readers, two finished and one still running
- **WHEN** the orchestrator evaluates the Shift
- **THEN** no new Round is opened

#### Scenario: A completed reader Round advances to the writer Round

- **GIVEN** a Round of three readers that have all reported
- **WHEN** the orchestrator evaluates the Shift
- **THEN** the next Round in the plan opens with one writing Role
- **AND** the writer's Run receives the readers' findings

#### Scenario: A swept READING Run does not block its Round forever

- **GIVEN** a reading Run whose pod died without reporting
- **WHEN** `ExpireRuns` reclaims it
- **THEN** the same Round re-opens with that reading Role only, and the round
  counter does not advance
- **AND** once the Role's attempt budget is spent the Round completes and the
  Shift advances
- **AND** the Round's remaining findings still reach the next Round

### Requirement: A failed writing Run re-opens its Round rather than advancing the plan

A Round whose WRITING Run ended `failed` SHALL NOT advance the plan. The
orchestrator SHALL re-open that Round in place — without incrementing the round
counter, which doubles as the index into the Team's plan — until the Role
exhausts an attempt budget, after which the Shift SHALL close at `needs_human`
naming the repeated failure.

The budget SHALL be split by who failed (ADR-0021). An attempt whose
`failure_reason` is an infrastructure reason — the pod was killed, the node
went away, the gateway did not answer — SHALL count against
`MaxInfraFailures`; every other attempt SHALL count against `MaxRunAttempts`.
The two SHALL close the Shift with different reasons, because the reason is
what tells a person whether to look at the ticket or at the cluster. An
unrecognised `failure_reason` SHALL count against `MaxRunAttempts`, so a reason
nobody set cannot buy unlimited infrastructure retries.

`failed` is retryable by construction — it is the sweeper's verdict on a pod
that stopped renewing, or the worker's own report that its pod was taken away —
which is what distinguishes it from a `stuck` Outcome, where a human is needed
and no retry fixes it (R4). The attempt counts SHALL be derived from the Runs
in the Round, not held in a counter.

A writing Run that reached its time limit without changing anything SHALL NOT
be retried: the worker SHALL report it `stuck` with failure reason `timeout`
(ADR-0214). When the worker cannot tell whether the Run changed anything, the
Run SHALL stay `failed`.

A writing Run's failure costs the work. Advancing over it means every later
Round reasons about a branch that was never written.

#### Scenario: The writer's pod dies

- **GIVEN** a Round whose only writing Run was reclaimed by `ExpireRuns`
- **WHEN** the orchestrator evaluates the Shift
- **THEN** the same Round re-opens with that writing Role
- **AND** the round counter does not advance
- **AND** no later Round of the plan is opened

#### Scenario: The writer keeps dying

- **GIVEN** a writing Role that has failed `MaxRunAttempts` times in one Round
  for reasons the agent is answerable for
- **WHEN** the orchestrator evaluates the Shift
- **THEN** the Shift closes at `needs_human`
- **AND** the close reason names the repeated failure rather than plan exhaustion

#### Scenario: The writer runs out of time without a change

- **GIVEN** a writing Run that a time limit stopped, whose branch on the forge
  did not move and whose checkout holds no new commit and no changed file
- **WHEN** the worker reports its Outcome
- **THEN** the Outcome is `stuck` with failure reason `timeout`, and its reason
  carries the agent's last words
- **AND** the Shift closes at `needs_human` without another writing Run

#### Scenario: The writer runs out of time with work in progress

- **GIVEN** a writing Run that a time limit stopped after it pushed, committed
  or edited something
- **WHEN** the orchestrator evaluates the Shift
- **THEN** the Round re-opens with that writing Role under `MaxRunAttempts`

#### Scenario: The writer's pod keeps being killed

- **GIVEN** a writing Role whose Runs in one Round all ended `failed` for
  infrastructure reasons
- **WHEN** the orchestrator evaluates the Shift, fewer than `MaxInfraFailures`
  times
- **THEN** the Round re-opens with that writing Role
- **AND** the Role's `MaxRunAttempts` budget is undiminished, because nothing
  about the work has been tried

#### Scenario: An outage lasts longer than one attempt

- **GIVEN** a Role of a planned Round whose newest Run failed for an
  infrastructure reason, and not for the first time in that Round
- **WHEN** the orchestrator evaluates the Shift
- **THEN** the Round re-opens only once 1, 5, 15 and then 60 minutes have passed
  since that Run finished
- **AND** the Shift stays open and the Work Item stays `active` meanwhile
- **AND** the first failure, and every failure the agent is answerable for, is
  retried at once

#### Scenario: The cluster keeps killing the writer

- **GIVEN** a writing Role whose Runs have failed `MaxInfraFailures` times in
  one Round for infrastructure reasons
- **WHEN** the orchestrator evaluates the Shift
- **THEN** the Shift closes at `needs_human`
- **AND** the close reason names the infrastructure failure, distinctly from
  the reason used when the agent itself kept failing

### Requirement: An outage before the agent starts is an infrastructure failure

When the worker cannot clone the repository because the forge did not answer,
answered with a server error or throttled the request, the Run SHALL end
`failed` with `infra_node`. When the Run's model key cannot be issued because
ploegd or the model gateway is unavailable, the Run SHALL end `failed` with
`infra_llm`, and ploegd's log SHALL name the cause. A refusal that a retry would
repeat SHALL end `stuck`: a missing repository, a refused credential, an
untrusted certificate or an inference account that is not in a state to issue.

#### Scenario: The forge restarts while tickets wait

- **GIVEN** a queued Work Item and a forge that refuses connections
- **WHEN** a worker claims it and the clone fails
- **THEN** the Run ends `failed` with `infra_node`
- **AND** the Work Item is retried without a person

#### Scenario: The gateway restarts while tickets wait

- **GIVEN** a model gateway that is down
- **WHEN** a worker asks ploegd for the Run's model key and gets HTTP 503
- **THEN** the Run ends `failed` with `infra_llm`
- **AND** the Work Item is retried without a person

#### Scenario: The repository is gone

- **WHEN** the forge answers the clone with HTTP 404
- **THEN** the Run ends `stuck` with git's own words

### Requirement: A plan-less Team's Run that failed on infrastructure keeps its attempt

A Team without a configured plan has one Round with one writing Role, and its
Shift closes when that Run finishes. When the Run ended `failed` for an
infrastructure reason, the Work Item SHALL be queued again without spending one
of its `MaxAttempts`. The failure SHALL count against `MaxInfraFailures`, and no
new Shift SHALL open for the item until a backoff of 1, 5, 15 and then 60
minutes has passed (ADR-0021). At `MaxInfraFailures` the item SHALL become
`stale`. The recorded reason SHALL point at the platform and not at the ticket.
Every other `failed` Run SHALL spend an attempt and be retried without a
backoff.

#### Scenario: The forge refuses the token

- **GIVEN** a plan-less Team and a forge that answers 401 when ploegd checks the
  repository at the claim
- **WHEN** the Shift closes on the `infra_node` failure
- **THEN** the Work Item is `queued` with its attempts unchanged and one
  infrastructure failure
- **AND** the sweep opens no Shift for it before the backoff ends

#### Scenario: The forge stays unreachable

- **GIVEN** a plan-less Team whose Runs keep failing for infrastructure reasons
- **WHEN** the item has failed `MaxInfraFailures` times
- **THEN** the Work Item becomes `stale`
- **AND** the recorded reason says the platform failed, not the work

### Requirement: A failed reading Run is retried, and a review that never came closes review_failed

A Round with a READING Role whose Runs all ended `failed` SHALL re-open in
place for that Role only, under the same two attempt budgets a failed writer
uses (ADR-0043). Readers of the same Round that succeeded SHALL NOT be re-run,
and the round counter SHALL NOT advance. A writing Run's failure in the Round
SHALL be handled first. The pool SHALL be checked when the retry is claimed,
so an unfundable retry opens no Run and parks the Shift as any unfundable Run
does.

When the Role's budgets are spent, the Round SHALL complete and the plan SHALL
advance. If the plan then ends and the last reading Round after the last
writing Round has a Role with no non-failed Outcome, the Shift SHALL close with
reason `review_failed` instead of `plan_exhausted`. With a writer's pull
request whose checks did not fail the Work Item SHALL still reach `awaiting_review`, and the tracker
comment SHALL say that no agent reviewed it and name the failure reason; it
SHALL NOT say the plan completed or that anything was approved.

#### Scenario: One of two reviewers fails

- **GIVEN** a review Round of two readers where one reported and the other's
  Run ended `failed`
- **WHEN** the orchestrator evaluates the Shift
- **THEN** the Round re-opens with the failed reader only
- **AND** the reader that reported is not run again

#### Scenario: The reviewer never reviews

- **GIVEN** a writer that opened a pull request and a reviewer that failed
  `MaxRunAttempts` times
- **WHEN** the orchestrator evaluates the Shift
- **THEN** the Shift closes `review_failed` and the Work Item reaches
  `awaiting_review`
- **AND** the tracker comment says the pull request was not reviewed by an
  agent and names the reviewer's failure reason

#### Scenario: A retried reviewer reviews

- **GIVEN** a reviewer that failed once and then reported on its retry
- **WHEN** the plan ends
- **THEN** the Shift closes as that review decides, never `review_failed`

#### Scenario: The review ends without a verdict

- **GIVEN** a reviewer that finished and gave no verdict
- **WHEN** the plan ends
- **THEN** the tracker comment names that reviewer and says whether it left
  findings to read
- **AND** it does not say that the plan completed

### Requirement: A Shift closes on plan exhaustion or a terminal Outcome

A Shift SHALL close when its Team's plan has no further Round, or when any Run
reports an Outcome that ends the work. A closed Shift SHALL record why, so
"why did this item stop" is a query rather than a reconstruction, and SHALL
release the item's live-Shift slot so a later re-mandate can open a fresh one.

#### Scenario: The plan runs out

- **WHEN** the last Round of a Team's plan completes
- **THEN** the Shift closes with a recorded reason
- **AND** the Work Item reaches `awaiting_review` when a writer opened or updated a pull request whose checks did not fail, so a person reviews and merges it; otherwise it reaches `needs_human`

#### Scenario: A writer does not follow a request for changes

- **GIVEN** a Shift that a person's request for changes opened on a pull
  request of an earlier Shift
- **WHEN** its writing Run changes nothing and the plan ends without a review
  that asks for changes
- **THEN** a comment on the pull request names the person, says that nothing
  changed and quotes the Run's reason
- **AND** the Work Item returns to `awaiting_review` while the pull request is
  open, so that the next request for changes opens a Shift

#### Scenario: The person who asked for changes is asked to review again

- **GIVEN** a Shift that worked on a person's request for changes, on a forge
  that can ask for another review
- **WHEN** the Work Item returns to `awaiting_review`, at the end of the Shift
  or once the forge's CI passes after it
- **THEN** Ploeg asks that person for a new review on the pull request, once
- **AND** it asks nobody while an agent still works on the request, or when the
  Work Item goes to `needs_human`

#### Scenario: A stuck Outcome freezes the plan

- **GIVEN** any Run reports `stuck` with a reason (R4)
- **AND** nobody was chosen to go on with its Role
- **THEN** the Shift closes, no further Round opens, and the item goes
  `needs_human` carrying that reason

#### Scenario: Another agent goes on with a stuck Role

- **GIVEN** a finished Round in which each Run that ended `stuck` did so after
  an agent worked on it, and has a Role whose choice names `whenStuck`
  (ADR-0222)
- **WHEN** the orchestrator evaluates the Shift
- **THEN** the same Round re-opens with those Roles, and `whenStuck` becomes the
  Work Item's choice for each of them
- **AND** the next Run works on the same branch and is briefed with why the one
  before it stopped
- **AND** the stuck Run no longer decides how the Shift goes on
- **AND** when the next Run ends `stuck` too, the Shift closes at `needs_human`

#### Scenario: An agent is tried beside a reading Role

- **GIVEN** a Work Item a person gave to Ploeg, whose choice for a reading Role
  names a `trial` (ADR-0224)
- **WHEN** the first Round with that Role opens and the trial has tasks left
- **THEN** a shadow Run of that Role with the tried agent opens beside its own,
  and the Shift budget goes up by what that Run may spend
- **AND** the Round completes when both have finished
- **AND** the Shift goes on as the Role's own Run decides, whatever the tried
  one reports

#### Scenario: An agent is tried beside a writing Role

- **GIVEN** a Work Item a person gave to Ploeg, whose choice for a writing Role
  names a `trial` (ADR-0224)
- **WHEN** the first Round with that Role opens, the trial has tasks left and
  the task has fewer than six versions
- **THEN** another version of the task is queued with the tried agent on that
  Role and the same choices for the other Roles

#### Scenario: A person chooses the version to go on with

- **GIVEN** a task with several versions, each with a draft pull request, and
  nobody chose one yet
- **WHEN** a person chooses one of them (ADR-0233)
- **THEN** its pull request is open and ready for review, and it holds the
  tracker task from then on
- **AND** the other versions become `withdrawn` with reason
  `another_version_chosen`, and their pull requests are closed
- **AND** a later assignment, edit or review reaches the chosen version, on the
  branch it already had

#### Scenario: A person takes the answer of a task that was a question

- **GIVEN** a Shift that closed `nothing_changed`, whose Work Item waits for a
  person
- **WHEN** a person takes the answer in an operator consumer, or closes the
  task in its tracker (ADR-0236)
- **THEN** the Work Item becomes `done`, and no Run opens
- **AND** an answer that is not taken keeps waiting for a person

#### Scenario: A person closes the task while a Run works

- **GIVEN** a Shift with a running Run whose tracker task a person closes and
  leaves closed, or deletes
- **WHEN** that Run finishes
- **THEN** no further Round opens and the Work Item becomes `withdrawn`
- **AND** Ploeg does not change the status of the task
- **AND** a comment names the pull request when one is still open and the task
  still exists

#### Scenario: A person stops work whose task Ploeg can no longer read

- **GIVEN** a stopped Work Item whose tracker task was deleted, is hidden from
  the connection, or sits in a Scope no connection covers any more
- **WHEN** a person cancels the Work Item
- **THEN** it becomes `withdrawn` and Ploeg writes nothing to the tracker
- **AND** without that cancel the Work Item keeps waiting, because the tracker
  does not say whether the task was deleted or hidden

#### Scenario: A person merges or closes the pull request while a Run works

- **GIVEN** a Shift with a running Run whose pull request a person merges, or
  closes and leaves closed
- **WHEN** that Run finishes
- **THEN** no further Round opens, whatever the Run's verdict
- **AND** the Work Item becomes `done` after a merge and `needs_human` after a
  close, as it does during review

#### Scenario: A reviewer approves after asking for changes

- **GIVEN** a Shift that a request for changes opened, and no writing Run in it
- **WHEN** the person who asked approves the pull request and nobody else's
  request stands
- **THEN** no writing Round opens and the Work Item returns to
  `awaiting_review`
- **AND** the tracker comment says who approved

### Requirement: A pull request is ready for review only when its checks passed on the pushed commit

After a writing Run opens or updates a pull request, the worker SHALL run the
configured checks on a fresh clone of the Run's branch at the pull request's
head, never in the agent's checkout, and SHALL report `incomplete` when the
clone is at another commit or the branch moves while the checks run
(ADR-0070). A Work Item SHALL NOT reach `awaiting_review` while the last
writing Run that opened or updated its pull request reported a `failed` or
`incomplete` verification. The pull request SHALL stay open. A configured plan
with fix rounds and budget left SHALL re-open its writing Round, whatever a
reviewer's verdict. Otherwise the Work Item SHALL reach `needs_human`: the
Shift SHALL close `checks_not_passed` when it would have been ready for review,
and keep the fix-round cap or budget reason when the fix loop ran out.

#### Scenario: The agent fixed the failure only in its checkout

- **GIVEN** a writer that pushed a commit failing a configured check and then
  fixed the file without committing it
- **WHEN** the worker verifies the Run
- **THEN** the verification is `failed` and names the pushed commit

#### Scenario: Failed checks with fix rounds left

- **GIVEN** a writer whose verification failed and a reviewer that approved
- **WHEN** the plan ends with fix rounds and budget left
- **THEN** the writing Round re-opens and the Work Item is not `awaiting_review`

#### Scenario: Failed checks with no fix round left

- **GIVEN** a writer whose verification failed or was incomplete
- **WHEN** the plan allows no fix round
- **THEN** the Shift closes `checks_not_passed` and the Work Item reaches
  `needs_human`

### Requirement: A pull request is ready for review only when the forge's CI passed on its head

A Work Item SHALL reach `awaiting_review` only when the forge's combined
commit status at the pull request's head, as the forge reports the head, is
`success`, or the forge reports no status for that commit (ADR-0119). While it
is `pending` the Shift SHALL stay open and SHALL close `ci_not_finished` once
the route's `ci.waitTimeout` (default 60 minutes) has passed. A failing check
the provider does not mark cancelled, and that does not also fail on the pull
request's base commit, SHALL re-open the writing Round as a fix round within
the fix-round cap and budget, whatever a reviewer's verdict, with each failing
check in the writer's briefing. That fix round SHALL NOT open while another
check on that commit is still running, unless that check is allowed to fail or
the route's `ci.waitTimeout` has passed. When such a check has failed while no worker
has claimed a Run of the review Round yet, the fix round SHALL open first, in
place of that Round, whose Runs finish as cancelled; a claimed review, and one
that waits while a check is still running, SHALL go on. When the writer of that fix round changes
nothing and the check still fails, the Shift SHALL close `ci_not_passed`. When
a person pushed the head, and did more than rebase what a Run delivered, the
Shift SHALL instead close `ci_not_passed`. A cancelled check, or one failing on the base commit too,
SHALL NOT open a fix round: Ploeg SHALL ask the forge to re-run CI once, and
SHALL close `ci_not_passed` when it still does not pass. On a forge
that cannot re-run CI, Ploeg SHALL instead wait up to the route's
`ci.waitTimeout` for every cancelled check to be reported again, and SHALL
close `ci_not_passed` when nobody re-ran it in time (ADR-0189). CI that the
forge failed before it ran anything SHALL count as a failing check; when the
pull request does not change the CI configuration, it SHALL be treated as a
cancelled check, and a deployment MAY let Ploeg start that CI once for each
head before it asks a person. A Work Item in
`awaiting_review` whose head CI stops being `success` SHALL leave
`awaiting_review` after the same wait and re-run. A Work Item parked in
`needs_human` with `ci_not_passed` or `ci_not_finished` SHALL reach `done` when
its pull request is merged, and SHALL return to `awaiting_review`, without a
new Shift, when the forge's CI is `success` on the head it was delivered at.

#### Scenario: Red forge CI with fix rounds left

- **GIVEN** a writer whose checks passed and a reviewer that approved
- **WHEN** a forge check on the pull request's head failed and is not cancelled
- **THEN** the writing Round re-opens with that check in its briefing

#### Scenario: Red forge CI while other checks still run

- **GIVEN** a pull request's head on which one forge check failed because of the
  change and two others still run
- **WHEN** the sweeper reads CI
- **THEN** no fix round opens yet
- **WHEN** the two others fail too
- **THEN** one fix round opens with all three checks in its briefing
- **WHEN** instead the two others are still running after the route's
  `ci.waitTimeout`
- **THEN** the fix round opens with the check that failed

#### Scenario: Red forge CI before the review started

- **GIVEN** a review Round that waits for a free worker
- **WHEN** a forge check on the pull request's head fails because of the change
  and no other check runs any more
- **THEN** the writing Round re-opens with that check in its briefing
- **AND** the review runs once, on the repaired commit

#### Scenario: Red forge CI the writer has nothing to fix for

- **GIVEN** a fix round that forge CI opened
- **WHEN** its writer reports stuck, or no change while the check still fails
- **THEN** the Shift closes `ci_not_passed`, no further Round runs, and the
  message names the check and what the writer said
- **WHEN** CI passes later on the same head
- **THEN** the Work Item returns to `awaiting_review` without a new Shift

#### Scenario: Red forge CI on a commit a person pushed

- **GIVEN** a person who pushed to the pull request while a Run worked
- **WHEN** a forge check on that commit failed and is not cancelled
- **THEN** the Shift closes `ci_not_passed`, no fix round runs, and the message
  says that whoever pushed the commit can finish it

#### Scenario: Cancelled forge CI

- **GIVEN** a forge check on the pull request's head that the forge reports
  cancelled
- **WHEN** one re-run still does not pass
- **THEN** the Shift closes `ci_not_passed`, no fix round runs, and the Work
  Item reaches `needs_human`

#### Scenario: Cancelled forge CI on a forge that cannot re-run

- **GIVEN** a cancelled forge check on a forge that cannot re-run CI
- **WHEN** a person re-runs it in the forge and it passes
- **THEN** the Shift settles as if CI had passed first time
- **WHEN** nobody re-runs it within the route's `ci.waitTimeout`
- **THEN** the Shift closes `ci_not_passed` and the message says nobody re-ran
  the named checks

#### Scenario: Forge CI that never started

- **GIVEN** a pull request that does not change the CI configuration
- **WHEN** the forge failed its CI without creating any job
- **THEN** no fix round runs, and Ploeg asks once on the pull request for
  someone to start CI in the forge
- **WHEN** a person starts it and it passes
- **THEN** the Shift settles as if CI had passed first time

#### Scenario: Forge CI that the change itself broke

- **GIVEN** a pull request that changes the CI configuration
- **WHEN** the forge failed its CI without creating any job
- **THEN** the writing Round re-opens with that check in its briefing

#### Scenario: A CI-parked Work Item's pull request moves on

- **GIVEN** a Work Item in `needs_human` whose last Shift closed `ci_not_passed`
- **WHEN** its pull request is merged
- **THEN** the Work Item reaches `done`
- **WHEN** instead the forge's CI passes on the head it was delivered at
- **THEN** the Work Item returns to `awaiting_review` and no Shift starts

#### Scenario: Forge CI still running

- **GIVEN** a forge check on the pull request's head that is still pending
- **WHEN** the route's `ci.waitTimeout` passes
- **THEN** the Shift closes `ci_not_finished` and the Work Item reaches
  `needs_human`

### Requirement: A change is shown after CI passed and before a person is asked to review

When a Shift would settle at `awaiting_review` and the forge's CI passed on the
pull request's head, Ploeg SHALL record the acceptance criteria the pull
request's description lists for that head (ADR-0217). When the deployment names
a CI job that shows a change and that head has the job, the Shift SHALL stay
open until the job ended or the deployment's wait (default 20 minutes) passed,
and SHALL then close as it would have without the job. Ploeg SHALL start a
manual job once, and SHALL NOT start one when the pull request changes the CI
configuration. The job SHALL NOT count as a CI check of the commit. A job that
failed, left no usable report or found a criterion not shown SHALL NOT open a
fix round and SHALL NOT keep the Work Item from `awaiting_review`; Ploeg SHALL
record why there is nothing to look at.

#### Scenario: The film is still being made

- **GIVEN** a head on which CI passed and whose job that shows the change runs
- **WHEN** Ploeg evaluates the Shift
- **THEN** the Shift stays open and the Work Item does not reach
  `awaiting_review`
- **WHEN** the job ends with a report
- **THEN** the Shift closes, the Work Item reaches `awaiting_review`, and its
  delivery facts carry the film and a result per criterion

#### Scenario: There is no film

- **GIVEN** a head whose job that shows the change failed, or did not end within
  the wait
- **WHEN** Ploeg evaluates the Shift
- **THEN** the Shift closes, the Work Item reaches `awaiting_review`, and its
  delivery facts say why there is no film

### Requirement: An exhausted budget pool parks the item rather than failing it

When `ClaimRole` raises `ErrBudgetExhausted`, ploegd SHALL move the Work Item
to `needs_human` with an R4 reason naming the spend. Retrying cannot fix
running out of money.

#### Scenario: The pool empties mid-Shift

- **GIVEN** a Shift whose remaining budget is below the viable floor
- **WHEN** the next Round would open
- **THEN** no Run is spawned, no attempt is burned, no credential is minted
- **AND** the item is `needs_human` with a reason naming the pool and the spend

