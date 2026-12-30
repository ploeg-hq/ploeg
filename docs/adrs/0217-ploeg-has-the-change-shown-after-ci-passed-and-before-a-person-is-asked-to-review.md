---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# Ploeg has the change shown after CI passed and before a person is asked to review

## Context and Problem Statement

A writer lists the acceptance criteria in the pull request, each with its proof and where to see it. A person still has to open the application and follow those steps, or read the diff. On 2026-12-29 the owner asked for what he gets on pull requests made with an assistant beside him: a short film of the change working, criterion by criterion. He described it as an extra step. The pull request can be made without it, and it has to be there before a person is asked to look, because a person needs the work in ready-to-read pieces.

Ploeg asks a person as soon as the reviewing agents approve and the forge's CI passes ([ADR-0119](0119-a-pull-request-is-ready-for-review-only-when-the-forges-ci-passed-on-its-head.md)). A film needs a browser and a running application. A Run has neither in most installations, and many projects already have both in their CI: a preview of the pull request and a job that may open it.

[ADR-0125](0125-a-writing-run-shows-its-change-in-a-walkthrough-a-person-can-repeat.md) lets the writer walk its own change and defers every image until Ploeg has object storage. None of it is built.

Who shows the change, when, and how does it reach the person without Ploeg storing films or trusting an agent's word?

## Decision Drivers

* It is made once, of the commit the person will read, and not of every push or fix round.
* It informs and does not decide. A missing or failed film must never keep finished work from a person.
* A criterion is shown only when something looked for the result and found it. The writer's own claim stays a claim.
* Ploeg does not know how to start a repository's application ([ADR-0077](0077-ploeg-knows-work-sources-and-change-destinations-never-vendors.md)).
* No film or picture in Ploeg's database.
* It costs no model call.

## Considered Options

* **After CI passed and before a person is asked, the repository's own CI job shows the change; Ploeg starts it, waits a bounded time and keeps its report**
* The writing Run films its own change
* A reading Role in the plan films the change
* The repository films on every push and Ploeg does nothing

## Decision Outcome

Chosen option: "**the repository's own CI job shows the change**". The Shift stays open for it between the CI gate and its close, which is where a person is asked.

1. **The step.** When the plan of a Shift is over, its pull request is ready for a person and the forge's CI passed on the head, Ploeg reads the "Done when" table of the pull request's description. When the head's CI has a job named `PLOEG_CHANGE_PROOF_JOB`, the Shift waits for that job, at most `PLOEG_CHANGE_PROOF_WAIT` (20 minutes). Then it closes as it would have. Without the setting, or in a repository without that job, there is no wait.
2. **One setting for the installation.** The operator names the job once. A repository takes part by having a job of that name, so a repository registered at runtime takes part too.
3. **Starting it.** Ploeg presses play on the job when it is manual, which makes the film once per finished commit. A job that starts by itself is waited for. The job then runs with what Ploeg's account may read, so Ploeg does not press play when the pull request changes the CI configuration, the rule of `PLOEG_START_CI` ([ADR-0189](0189-a-forge-that-cannot-re-run-ci-waits-for-a-person-and-a-ci-parked-item-follows-its-pr.md)).
4. **It is no check.** Ploeg leaves the job out of the commit's status. A film that is being made does not make CI pending, and one that failed opens no fix round.
5. **The report.** The job leaves `change-proof/report.json` among its artifacts ([change-proof.v1](../contracts/change-proof.v1.schema.json)): a film, a picture before and after, and per criterion `shown`, `not_shown` or `not_tried` with a note, the second in the film and a picture. A report row belongs to the criterion with the same words. A report cannot add a criterion, and one that names a path outside its directory is refused as a whole. A job that made no film says why in `note`.
6. **What Ploeg keeps.** `change_proofs` has one row per Shift and head: the criteria, the report, the job and one of the states `described`, `making`, `made` and `missing`. The files stay in the forge's CI job.
7. **The operator API.** The delivery facts carry `changeProof`. `GET /api/v1/operator/work-items/{id}/change-proof/{commit}/{file}` hands on a file from the forge. A file is asked for by a name from the facts, so no request reaches another artifact.
8. **On the pull request** the job itself places its film, with the rights the repository gave it. Ploeg writes no comment about it.

GitLab only for now: Ploeg's GitHub and Forgejo providers have no call to start a job or read its files. There the facts carry the criteria from the description.

ADR-0125 stands. Its walkthrough would give the steps in the Run's report instead of in the description, and this record gives the pictures it deferred.

### Consequences

* Good, because a person gets a film with a tick per criterion that a browser gave, and the agent that wrote the change did not.
* Good, because a project with a preview per pull request needs one CI job and no change to its agents.
* Good, because the facts show the criteria with their proof in every project, also without the job.
* Bad, because a person is asked up to `PLOEG_CHANGE_PROOF_WAIT` later.
* Bad, because a film lives as long as the job's artifacts. Set `expire_in` to the time a review may take.
* Bad, because a change to the job itself is not shown until a person starts it.
* Neutral, because a criterion the film did not show goes to the person and not back to the writer. The steps are the writer's own words, and a wrong step looks like a wrong change. Whether to send such work back needs numbers first.

### Confirmation

* `go test ./pkg/shiftengine/`, `change_proof_test.go`: nobody is asked while the job runs, a person is asked once when it is done, a film that is already there costs no wait, every kind of missing film and an unreachable forge still end at a person, and a commit with red CI is not filmed.
* `go test ./pkg/changeproof/`: reading the table, and each report that is refused.
* `go test ./pkg/provider/gitlab/`, `proof_job_test.go`: the newest job is found on the head and on its merged result, play is pressed once, the job is left out of the commit's status, and object storage does not get the token.
* `go test ./pkg/httpapi/`, `change_proof_test.go`: the facts match the published schema, only the proof's own files are handed on, and only within the consumer's Teams.

## Pros and Cons of the Options

### The writing Run films its own change

* Good, because it can film again while it works.
* Bad, because it needs the application, its data and a browser in the Run, which most repositories cannot give it.
* Bad, because the writer then judges its own work, and films again after every fix round.

### A reading Role in the plan films the change

* Good, because a Role has its own agent, model and budget, and could judge what it sees.
* Bad, because it needs the same running application, and a way past a preview's sign-in that a CI job already has.
* Bad, because it pays a model for steps that are already written down. A Role can take over this place later: it would leave the same report.

### The repository films on every push and Ploeg does nothing

* Good, because it needs no change to Ploeg.
* Bad, because the person is asked while the film is still being made, and every fix round is filmed for nobody.
* Bad, because a consumer cannot show the film or its result per criterion beside the review.

## Re-evaluation triggers

* Twenty Shifts waited for a proof: check how many were `made`, how many `missing` and why, and how often `not_shown` was a fault in the change.
* A repository on GitHub or Forgejo wants a film.
* A person asks for work whose criterion is `not_shown` to go back to the writer by itself.
* An installation gives a Run a browser and a running application.

## More Information

* The request: the owner, 2026-12-29.
* Set up: [Show the change before a person reviews it](../how-to/show-a-change-before-review.md).
* GitLab's calls: [run a job](https://docs.gitlab.com/api/jobs/#run-a-job) and [download a single artifact file](https://docs.gitlab.com/api/job_artifacts/), read on 2026-12-29.
* 2026-12-30: amended in part by [0234](0234-ploeg-tells-an-agent-only-what-it-cannot-know-and-the-repository-decides-what-the-work-looks-like.md) (proposed): the criteria come from the writer's report (`doneWhen`) when the description has no "Done when" table. A repository whose job reads the table asks for it in its own `AGENTS.md`.
* 2026-12-30: amended in part. A criterion of the report may also carry `test`: `passed`, `failed` or `not_run`, for the test the criterion names, in the job's own pipeline. The owner asked that day for proof of changes that have no page, such as an API or an import. `result` stays about the browser, so a passed test is never called `shown`. A report whose criteria only have tests that passed or failed makes the proof `made`. The field is optional in version 1: an older Ploeg ignores it and shows the note.
