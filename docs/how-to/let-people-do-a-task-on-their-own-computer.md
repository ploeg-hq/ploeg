---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-12-30
verified_by: "Read pkg/httpapi/own_computer.go, pkg/store/own_computer.go and ops/helm/ploeg/values.yaml; the requests and refusals below are the ones pkg/httpapi/own_computer_test.go exercises. Not run against a live forge."
---

# Let people do a task on their own computer

A person can do a writing Role's work on their own computer: in the cockpit they use, such as Orca or T3 Code, or by hand in an editor. They use their own coding agent, subscription and Git access. When they hand the work in, Ploeg opens the pull request and the Shift goes on: the reviewer reads it, a fix round follows when that is needed ([ADR-0230](../adrs/0230-a-person-does-a-writing-run-on-their-own-computer-and-the-forge-decides-what-they-delivered.md)).

## Before you switch it on

What Ploeg guarantees for a worker it does not guarantee here:

| Subject | On a person's own computer |
| --- | --- |
| Isolation | None. The agent can do what the person can do on that computer. |
| Spend | Not counted and not limited. The person's own subscription or key pays, and the Shift's budget stays as it was. |
| Leaked secrets | Ploeg does not watch the agent's output. |
| Checks before review | Only the forge's CI and the reviewer. The worker's own checks do not run. |
| Access | The person needs push rights to the repository itself. Ploeg does not read forks. |

A Team whose plan sets `independentReview.model` cannot offer it, because nothing proves which model the person's agent ran.

## Switch it on

Name the Teams in the chart's values, or `"*"` for all of them:

```yaml
executor:
  ownComputer:
    teams: [builders]
    timeout: 168h
```

`timeout` is how long a person keeps a Run they took. Without the chart, set `PLOEG_OWN_COMPUTER_TEAMS` and `PLOEG_OWN_COMPUTER_TIMEOUT` ([configuration](../reference/configuration.md)).

`GET /api/v1/operator/teams` then lists `own-computer` under the `harnesses` of every Role of those Teams that writes. No Role uses it unless someone chooses it.

## Do a task

A consumer such as Unfold makes these calls for the person. Each needs a consumer credential with a command scope and names the person in `X-Ploeg-Actor` or `X-Ploeg-Acting-User`.

1. Admit the Work Item with `own-computer` as the Harness, for the Work Item or for one Role. The Work Item waits as `needs_human`, and `waitingForClient` names the person and `"harness": "own-computer"`.

2. Take it. The answer has the repository, the branch and what to tell the agent:

   ```sh
   curl -X POST "$PLOEG_URL/api/v1/operator/work-items/42/take" \
     -H "Authorization: Bearer $PLOEG_OPERATOR_TOKEN" -H "X-Ploeg-Actor: person-1"
   ```

3. Start from `work.ref`, work on `work.branch` and push that branch. The agent does not open a pull request.

4. Hand it in, with the report the agent wrote in `$(git rev-parse --git-path ploeg-outcome.json)` if there is one:

   ```sh
   curl -X POST "$PLOEG_URL/api/v1/operator/work-items/42/hand-in" \
     -H "Authorization: Bearer $PLOEG_OPERATOR_TOKEN" -H "X-Ploeg-Actor: person-1" \
     -H "Content-Type: application/json" \
     -d "$(jq -n --rawfile report "$(git rev-parse --git-path ploeg-outcome.json)" '{report: $report}')"
   ```

Verify: the answer has `outcome: pr_opened` and the pull request's link, and the Work Item's next Run is the reviewer's.

To stop, call `hand-back`. `{}` leaves the Run waiting for the person, `{"toAgent": true}` gives it to the agent the Role normally has.

## When something is refused

| Answer | Cause | Fix |
| --- | --- | --- |
| `harness_not_allowed` at admission | The Team is not in `executor.ownComputer.teams`, or none of its chosen Roles writes | Name the Team, or choose it for the writing Role |
| `no_own_computer_run` | The Work Item's next Run is an agent's | Nothing, or admit it with `own-computer` |
| `person_unknown` | The Work Item came from a tracker and its user is not in `trackers.<tracker>.people` | Add the person, or hand it to the agent |
| `not_your_run` | The Run acts for someone else | That person takes it, or hands it back |
| `branch_held` | Another Run writes the same pull request's branch | Take it when that Run has finished |
| `nothing_pushed` | The branch holds no new commit on the forge and the report does not say why | Commit, push and hand in again, or write in the report why nothing had to change |
| `not_taken` | The time ran out, the work was stopped, or nobody took it | Take it again when it waits; the branch keeps what was pushed |
| `forge_unavailable` | Ploeg could not reach the forge or open the pull request | The Run stays with the person. Hand it in again; look in ploegd's log for the forge's answer |
