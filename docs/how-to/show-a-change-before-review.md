---
type: how-to
audience: [operator, owner]
owner: ploeg
last_verified: 2026-12-30
verified_by: "Read pkg/shiftengine/change_proof.go, pkg/changeproof/changeproof.go, pkg/provider/gitlab/proof_job.go, pkg/httpapi/change_proof.go, cmd/ploegd/main.go and ops/helm/ploeg/values.yaml; go test ./pkg/changeproof ./pkg/shiftengine ./pkg/provider/gitlab ./pkg/httpapi. The GitLab calls were tested against a stand-in written from GitLab's API pages; no job ran on a real GitLab."
---

# Show the change before a person reviews it

**Goal:** when Ploeg asks a person to review, there is a short film of the change working, with a result per acceptance criterion. A CI job of the repository makes it, once, after the agents are done and CI passed. A person is asked when the job is done ([ADR-0217](../adrs/0217-ploeg-has-the-change-shown-after-ci-passed-and-before-a-person-is-asked-to-review.md)).

Without this setup nothing waits and nothing breaks. Ploeg then hands an operator consumer the criteria the writer reported, each with its proof and where to see it. That works on every forge. The film works on GitLab only.

## What the repository needs

- **The change running somewhere the job can reach**, with data to see it with: a preview of the pull request, or the application started inside the job. Ploeg does not start an application.
- **A way in.** When the application or its preview asks for a sign-in, the job needs a test account or a token of its own. Use an account that sees invented data only: everyone who may read the pull request can watch the film.
- **A script that follows the steps** and records the browser. The steps are in the "Where to see it" column of a table in the pull request's description, which the repository asks its authors for.

## 1. Ask for the table

Ploeg does not tell an agent what a description looks like. The repository does ([ADR-0234](../adrs/0234-ploeg-tells-an-agent-only-what-it-cannot-know-and-the-repository-decides-what-the-work-looks-like.md)), so put this in its `AGENTS.md`. People and other agents then write the table too. Change the words to what your script reads.

```markdown
## Pull requests

End the description with this table, one row for each acceptance criterion:

| Done when | Proof | Where to see it |
| --- | --- | --- |

- "Proof" is the exact name of the test that checks the row, between backticks.
  When nothing checks it, write "Not proven:" and why.
- "Where to see it" is a path and the steps, with every name as the screen shows
  it: as "Planner", /orders, click "New order", fill "Amount" with "3", choose
  "Blue" in "Colour", "Order saved". The quoted texts to find come last. Text
  that must be gone is: no "Order saved". For one row of a list: click "Remove"
  at "Order 12". Write "-" when no page shows the change.
```

## 2. Add the job

Give it the same name in every repository. Make it manual, so that it runs once for the finished commit and not after every push. Ploeg presses play. `allow_failure` keeps the pipeline green while it waits.

```yaml
change-film:
  stage: review
  image: mcr.microsoft.com/playwright:v1.57.0-noble
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
      when: manual
      allow_failure: true
  timeout: 15 minutes
  script:
    - node scripts/change-film.mjs
  artifacts:
    when: always
    expire_in: 30 days
    paths: [change-proof/]
```

`when: always` keeps the report when the job fails. A film is gone when the artifacts expire, so take a time longer than a review may wait.

The job reads the description from `GET /projects/:id/merge_requests/:iid` with its `CI_JOB_TOKEN`. GitLab cuts `CI_MERGE_REQUEST_DESCRIPTION` off at 2,700 characters.

A job that starts by itself works too. Ploeg then waits for it and starts nothing.

## 3. Leave a report

The job writes `change-proof/report.json` ([schema](../contracts/change-proof.v1.schema.json)) and puts its files next to it:

```json
{
  "version": 1,
  "film": "demo.webm",
  "before": "before.png",
  "after": "after.png",
  "criteria": [
    { "doneWhen": "An order can be saved", "result": "shown", "seconds": 4.5, "picture": "scenes/01.png" },
    { "doneWhen": "A locked order cannot be changed", "result": "not_shown", "note": "\"This order is locked\" was not on the page" },
    { "doneWhen": "Old orders keep their number", "result": "not_tried", "test": "passed", "note": "No page shows this" }
  ]
}
```

- `doneWhen` repeats the words of the row in the table. A row with other words is left out.
- `shown` means the script looked for the text and found it. Without a look it is `not_tried`.
- `test` says what the test under "Proof" did in this pipeline: `passed`, `failed` or `not_run`. Leave it out when the job does not look at tests.
- When there is no film, write only a reason a person can act on: `{"version": 1, "note": "The preview did not start within 10 minutes."}`.
- Paths are relative to `change-proof/`. Films are `.webm` or `.mp4`, pictures `.png`, `.jpg` or `.webp`. Ploeg refuses the whole report when a path leaves the directory.

### A row that no page shows

An API, an import or a background job has no page to film. Its test can prove it. Let the job read the test report of its own pipeline, for example JUnit XML handed on as an artifact:

- `passed` only when a test of exactly that name ran and passed. When several tests have the name, all of them have to.
- `failed` when it ran and did not pass.
- `not_run` when it was skipped, or when no test has the name. Say in `note` which it was.
- Never match a name that only looks like it. Leave `result` at `not_tried`: that field is about the browser, and nobody looked.

A report of tests alone is enough. Let the job then run without a preview, under the same name.

## 4. Name the job to Ploeg

```yaml
env:
  PLOEG_CHANGE_PROOF_JOB: change-film
```

This covers every GitLab repository Ploeg works in. One that has no job of this name is reviewed as before. `PLOEG_CHANGE_PROOF_WAIT` is how long a Shift waits for the job, 20 minutes unless you set another duration. Take longer than the job's own `timeout`.

**A job that Ploeg starts runs an agent's code as Ploeg's account.** Its `CI_JOB_TOKEN` may read what that account may read, and it gets the project's unprotected CI variables. Limit which projects accept the token with the [job token allowlist](https://docs.gitlab.com/ci/jobs/ci_job_token/) and keep deployment secrets in protected variables. Ploeg does not start the job when the pull request changes the CI configuration.

## Check that it works

1. Let Ploeg finish one Work Item in the repository. After its reviewers approved and CI passed, the job starts and the Work Item stays `active`.
2. When the job is done, the Work Item is `awaiting_review`.
3. Read its delivery facts, `GET /api/v1/operator/work-items/{id}/facts`. `changeProof.state` is `made`, and `changeProof.criteria` has a `result` for each criterion the job tried, and a `test` where it looked at the test.

| What you see | Cause | Fix |
| --- | --- | --- |
| `described` | The head has no job of that name, or the forge is not GitLab | Compare the name, and check that the job's `rules` match a merge request pipeline |
| `missing`, "was not done within 20m0s" | The job is slower than the wait, or no runner took it | Raise `PLOEG_CHANGE_PROOF_WAIT`, or give the job a runner |
| `missing`, "changes the CI configuration" | Ploeg starts no job the pull request could have written | Read the change, then press play in GitLab |
| `missing`, "left nothing to look at" | No `change-proof/report.json` among the artifacts, or Ploeg refused it | Read the ploegd log line `change proof: no usable report` |
| `missing`, "could not start or read the CI job" | Ploeg's account may not run jobs in the project | Give it at least the Developer role |
| A criterion without `result` | The report has other words in `doneWhen` | Copy the cell from the table |
| `not_shown` on work that is right | The steps in the table are not the ones the application needs | Read `note`. The person decides; Ploeg does not send the work back for it |
