---
type: how-to
audience: [operator, consumer]
owner: ploeg
last_verified: 2026-12-30
verified_by: "Ran every request below in pkg/httpapi/own_work_test.go against a real PostgreSQL with stand-in forges and trackers; go test ./pkg/store/ ./pkg/shiftengine/ ./pkg/httpapi/ -run Own"
---

# Do a Work Item yourself

Use this when a person does a task without handing it to an agent, in a terminal, an editor or a cockpit for several agents, and wants it to count like the rest: one Work Item, a review by the Team's reader, and the film and result per criterion on their own pull request. The decisions are in [ADR-0227](../adrs/0227-a-person-does-a-work-item-themselves-and-ploeg-reads-their-pull-request-on-it.md); the exact requests in the [contract](../contracts/README.md#a-person-does-the-work-themselves).

A consumer such as a web application makes these calls for the person. The examples use `curl` with a consumer that may execute (`execute: true`) and, for a tracker task, read the tracker (`readTrackers`).

## 1. Say that you do it

```sh
curl -X POST "$PLOEG/api/v1/operator/own-work" \
  -H "Authorization: Bearer $TOKEN" -H "X-Ploeg-Actor: robin" -H "Content-Type: application/json" \
  -d '{"requestId": "sort-orders-1", "team": "silver", "target": "app",
       "task": {"connection": "vikunja", "externalId": "624"}, "reviewWhenOpened": true}'
```

Give `title` and `description` instead of `task` for work that is on no board, or only `workItemId` for a Work Item that exists. The answer names the branch to work on, such as `own/vik-624-sort-orders-by-date`. On a Work Item that had a branch before, yours or an agent's, it is that branch. Send `branch` to use one of your own.

No agent starts and nothing is spent. The task moves to the status for active work, without a comment.

## 2. Open the pull request

Push the branch to the repository itself and open a pull request from it. Ploeg takes it at once when the forge sends ploegd its `pull_request` webhook, and within one review reconcile interval (default 10 minutes) otherwise. The Work Item is then `awaiting_review`, and so is the task.

A pull request from another branch is yours to name:

```sh
curl -X POST "$PLOEG/api/v1/operator/work-items/81/own-work/pull-request" … -d '{"number": 57}'
```

## 3. Have it read

With `reviewWhenOpened` the review starts by itself once the pull request is open and no draft. Otherwise ask for it, and again after you changed something:

```sh
curl -X POST "$PLOEG/api/v1/operator/work-items/81/own-work/review" … -d '{"budgetUsd": 1}'
```

The reading Roles of the Team's last review Round read your branch. Their findings are a comment on the pull request. With a [film of the change](show-a-change-before-review.md) set up, that is made too, from the "Done when" table in your pull request. No agent changes your branch.

| The review ends with | The Work Item is |
| --- | --- |
| An approval, or no verdict | `awaiting_review`: a person can merge |
| A request for changes, failed CI, or no budget left | `needs_human`: it is your turn |

## 4. Finish, or hand it over

- **Merge** the pull request. The Work Item is `done`, and the task too when Ploeg closes tasks on a merge.
- **No pull request?** `POST …/own-work/finish` says that the work is done.
- **Let agents go on:** `POST …/own-work/hand-over`, optionally with `budgetUsd`, or assign the task to Ploeg. The Team's whole plan then runs on your branch when there is a pull request, and on a branch of its own otherwise. Push what you have first.

## Symptoms

| Symptom | Cause | Fix |
| --- | --- | --- |
| `agents_work_on_it` | Agents work on this Work Item or are about to | Take it over or cancel it first |
| `awaits_review` | An agent's pull request for it waits for a person | Review that one, or ask for changes there |
| `another_persons_work` | Somebody else said that they do it | Agree with them. Assigning the task to Ploeg or cancelling the Work Item ends their claim |
| `unknown_target` | The repository is no registered Work Target | [Register it](register-work-targets-at-runtime.md); it need not be ready for agents |
| The pull request is not found | It comes from a fork, from another branch, or the forge connection cannot list pull requests | Push the branch to the repository itself, or name the number |
| `team_cannot_review` | The Team's plan has no reading Role, or only shadows and planners | Add a reading Role to the plan |
| The review did not start by itself | The pull request is a draft | Mark it ready for review |
