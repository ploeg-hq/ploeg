---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-10-24
verified_by: "Read ops/helm/ploeg/{values.yaml,values.schema.json,templates/_helpers.tpl}, pkg/worker/{toolchain,verify,basesync,worker}.go, pkg/shiftengine/{engine,reviewloop,forge_ci_gate,review}.go, pkg/config/{ci,fast_check}.go, pkg/provider/{forgejo,github,gitlab}, pkg/harness/skills and cmd/ploeg-worker/main.go"
---

# Give Runs a toolchain and checks

**Symptom:** agents open pull requests that fail formatting, linting or tests in CI, and the pull request says the checks were "left to CI" because the Run had no toolchain.

**Goal:** mount the target repository's toolchain into every Run, tell the agent which checks to run, and have the worker run them again on the pushed commit after a writing Run and post the result on the pull request. A Work Item reaches `awaiting_review` only when those checks passed and the forge's own CI passed on the pull request's head. [ADR-0035](../adrs/0035-runs-get-ploeg-owned-skills-mounted-toolchains-and-worker-verification.md) records the design, [ADR-0070](../adrs/0070-a-pull-request-is-ready-for-review-only-when-its-checks-passed-on-the-pushed-commit.md) the rule for the worker's checks, and [ADR-0119](../adrs/0119-a-pull-request-is-ready-for-review-only-when-the-forges-ci-passed-on-its-head.md), which supersedes it, adds the forge's CI.

Read [Before you start](index.md#before-you-start) for names. Make the change in the GitOps repository's HelmRelease values, not with `kubectl`.

## 1. Pick a toolchain image

Choose an image that holds the toolchain at a fixed path, pulled through your registry proxy and pinned by digest, for example the official `golang` image. The kubelet pulls it, not the Run, so the worker pod's egress policy does not apply to the pull.

The toolchain's binaries must run in the agent image. Go's binaries are statically linked and run anywhere. A dynamically linked toolchain, such as Node.js, needs an image built for the same C library as the agent image (musl for the Alpine-based `agent-runner`).

## 2. Configure the harness block

Set `toolchains` and `verify` on `executor.harness`, a team's `harness` block or a Role's `harness` block. The most specific block wins, one field at a time:

```yaml
executor:
  teams:
    - name: silver
      harness:
        toolchains:
          - name: go
            image: registry.example.com/library/golang:1.27-alpine@sha256:<digest>
            path: [/usr/local/go/bin]
            env: {GOTOOLCHAIN: local}
        verify:
          - test -z "$(gofmt -l .)"
          - go vet ./...
          - go test ./...
        verifyTimeout: 20m
```

- `path` lists directories inside the image. The chart mounts the image at `/opt/ploeg/toolchains/<name>`, and the worker puts `/opt/ploeg/toolchains/<name>/<path>` in front of the harness's `PATH`.
- `env` is added to the harness environment. `GOTOOLCHAIN=local` stops `go` from downloading the toolchain a `go.mod` asks for.
- `verify` lines run with `sh -c` from the repository root, in order, and stop at the first failure. A formatter that lists files and exits 0 needs a wrapper that fails on output, as above.

Image volumes need Kubernetes 1.35 or later.

## 3. Check dependency downloads

A check that downloads dependencies fails in the sandbox unless the worker pods can reach a source for them. Go modules come from `proxy.golang.org`, which default-deny egress blocks. Either allow egress to an in-cluster module proxy and set `GOPROXY` in the toolchain's `env`, or use an image that already carries the module cache and set `GOMODCACHE` and `GOFLAGS=-mod=mod` with `GOPROXY=off`. Without either, keep only dependency-free checks such as `gofmt` in `verify`.

A Git submodule that lives in another repository is a dependency too. The worker clones the Run's own repository without its submodules, and the forge proxy refuses every other repository, so the submodule's directory stays empty and a check that needs it fails in the sandbox. Say in the repository's `AGENTS.md` which checks to leave to CI, or put the shared code in the toolchain image. On GitLab, read [what CI can reach](#what-ci-can-reach-on-gitlab) first: CI on an agent's push cannot check out a private submodule either.

## 4. Verify

After Flux applies the release:

1. A worker pod starts only when every toolchain directory exists. If one is missing, the pod log says `toolchain "<name>": ...` and the pod exits before it claims anything.
2. The pod log of a Run has `prepared the Run's sandbox` with the counts of skills, toolchains and verify commands.
3. After a writing Run opens or updates a pull request, the pod log has `verified the pushed commit`, the Run's summary ends with `[Ploeg verification passed]`, `[Ploeg verification failed: <command>]` or `[Ploeg verification incomplete: <reason>]`, and the pull request has a comment headed "Ploeg verification" when the Run belongs to a Shift.

The worker runs the checks in a fresh clone of the Run's branch, not in the agent's checkout, and only when that clone is at the pull request's head. The checks get an empty `HOME` and `TMPDIR` of their own, so no configuration or cache the agent left decides the result. A tool that caches in `HOME`, such as Go or npm, therefore starts cold: set `verifyTimeout` for that. If the branch moves while the checks run, the result is `incomplete`. The worker also sends the result as a structured `verification` record on the Run's outcome: the full commit, and each check with its exit status and times. Ploeg stores it with the Run, and the usage report on the pull request takes the result and commit from it. The summary and findings text is for people to read; an agent cannot change the reported result by writing a marker of its own.

## The forge's CI

After the worker's checks pass, the Shift does not settle until the forge reports the combined status at the pull request's head. A forge that reports no status for the commit counts as passed, so a repository without CI keeps working. A GitLab pipeline that failed before it created a job leaves no status, so Ploeg reads the newest pipeline then and counts a failed one as a failing check named `pipeline`.

- **Pending.** The Shift stays open and the sweeper reads the CI again on every pass, up to the route's `ci.waitTimeout`, then the Work Item goes to `needs_human` with close reason `ci_not_finished`. Set it on a target or a project in ploegd's config file:

  ```yaml
  targets:
    ploeg:
      repo: acme/widgets
      ci:
        waitTimeout: 90m
  ```

- **Failed because of the change.** A failing check the forge does not mark cancelled, and that does not fail on the pull request's base commit too, re-opens the writing Round like a failed verification, within the same fix-round cap and budget. Ploeg first waits until the other checks on that commit ended too, at most `ci.waitTimeout`, so that one fix round repairs everything CI found. The writer's briefing names each failing check and its link. On GitLab it also holds the end of the log of the first three failing jobs, at most 16 KiB each, so the agent reads the error itself. The log is untrusted text to the agent, Ploeg removes the key formats it knows and stores none of it. It goes to the Run's model, so mask secret CI variables in GitLab. On Forgejo and GitHub the briefing has the link only. The agent cannot fetch a pipeline or a job log itself: its forge proxy refuses that with `forbidden_endpoint`, because such a log would reach the model unmarked and with its keys. A reviewer's approval does not override it. When CI ends red while the review still waits for a free worker, the writer repairs it first and the review reads the repaired commit; a review that already started goes on. When that review asks for changes, the writer gets the failing checks together with its findings. The reviewer of the repaired commit gets the same checks and logs, to judge whether the repair takes the cause away.
- **Failed, and the writer changed nothing.** A failure can have its cause outside the repository, such as a test environment that is down. When the writer of the fix round reports stuck or delivers no change while CI still fails, no further Round runs on the same commit. The Work Item goes to `needs_human` with close reason `ci_not_passed`, and its tracker comment names the check and what the writer said about it. Run CI again on that commit: when it passes, the Work Item returns to `awaiting_review` by itself.
- **Failed on a commit a person pushed.** No agent works on it, because making CI pass could undo what that person was working on. The Work Item goes to `needs_human` with close reason `ci_not_passed`, and the message says that whoever pushed the commit can finish it. On GitLab, someone who only rebased the pull request pushed nothing of their own, so its checks are still the agent's to fix.
- **Passed again before the repair started.** A person can run a flaky job again while the fix round waits for a worker. When CI then passes on the head, Ploeg takes the fix round back at its next sweep (`PLOEG_SWEEP_INTERVAL`, 15 seconds by default): a change the reviewer approved goes to `awaiting_review`, and one nobody reviewed yet gets its review. A fix round that a worker claimed goes on.
- **Allowed to fail.** A GitLab job with `allow_failure` may end red without holding the pull request back or opening a fix round, as in GitLab's own pipeline status.
- **Run on the merged result.** With [merged results pipelines](https://docs.gitlab.com/ci/pipelines/merged_results_pipelines/) GitLab tests a commit of its own, the change merged into the target branch, and the head of the merge request carries no job. Ploeg takes the checks of that commit as the checks of the head it merges. It does so too when the push itself started a pipeline that made no job. A pipeline for an older head does not count.
- **Failed in a child pipeline.** A GitLab job with `trigger: include:` and `strategy: depend` ends red when the [child pipeline](https://docs.gitlab.com/ci/pipelines/downstream_pipelines/) it started does, and has no log of its own. Ploeg names the jobs that failed in the child pipeline, such as `tests / unit`, and links to each one's log. For a pipeline in another project it names the trigger job and links to that pipeline. Without `strategy: depend` GitLab does not wait for the child pipeline, and neither does Ploeg.
- **Cancelled, or failing on the base too.** Ploeg asks the forge to re-run CI on the head once, without a fix round. If it still does not pass, the Work Item goes to `needs_human` with close reason `ci_not_passed`. GitHub re-runs the failed and cancelled jobs of the commit's workflow runs. Ploeg's Forgejo and GitLab providers cannot re-run CI: Forgejo's API has no re-run call for Actions, and the GitLab provider does not call GitLab's pipeline retry yet. On them Ploeg comments on the pull request that CI was cancelled and waits, up to `ci.waitTimeout`, for someone to re-run the cancelled checks in the forge; the re-run's result is then judged like any other ([ADR-0189](../adrs/0189-a-forge-that-cannot-re-run-ci-waits-for-a-person-and-a-ci-parked-item-follows-its-pr.md)). A check that only fails because it also fails on the base commit is not waited for.
- **Ended by the runner.** GitLab says why a job failed. When its runner fell over, no runner took the job, its image could not be pulled, the CI minutes ran out or GitLab itself could not carry on, nothing in the change is wrong and a fix round would cost money for nothing. Ploeg names the job on the pull request, asks for a re-run and waits up to `ci.waitTimeout`, as for a cancelled check. A job that ran longer than it may stays the writer's to fix, a job that was killed out of memory too because GitLab reports it as a failed script, and so does every such job when the pull request changes the CI configuration, because that can name an image that does not exist ([ADR-0190](../adrs/0190-ploeg-reads-ci-through-a-ci-port-gates-only-on-required-checks-and-handles-each-failure-by-its-cause.md)). GitHub and Forgejo do not tell Ploeg this cause, so there such a job reads as failed by the change.
- **Never started.** GitLab fails a pipeline without creating a job when its configuration is invalid, or includes a file that the user who pushed may not read. When the pull request changes the CI configuration, that is the writer's to fix like any failing check. When it does not, no agent works on it, because an agent could only make CI start by removing what the repository checks. Ploeg asks on the pull request for someone to start the pipeline and waits up to `ci.waitTimeout`, as for a cancelled check. With `PLOEG_START_CI=true` (chart `env.PLOEG_START_CI`) Ploeg starts it first, with its own account and once for each head commit, and asks a person only when GitLab refuses. It does so as soon as the review of that commit opens, so the agent's code runs in CI before an agent or a person has read it. Before you turn it on, know what it gives away: the jobs run code an agent wrote, and their `CI_JOB_TOKEN` reads what Ploeg's account may read. Limit that with the [job token allowlist](https://docs.gitlab.com/ci/jobs/ci_job_token/) of the projects it must not reach, and keep secrets in protected variables, which a merge request from an unprotected branch does not get.
- **After the hand-off.** When the head CI of an item already in `awaiting_review` stops being green, the review reconcile applies the same wait and re-run, then moves it to `needs_human`. The Shift that wrote the pull request has closed, so no fix round runs and no new Shift starts by itself.
- **After the CI gate parked it.** A Work Item in `needs_human` with `ci_not_passed` or `ci_not_finished` still follows its pull request. A merge marks it `done`. CI that turns `success` on the head Ploeg delivered moves it back to `awaiting_review` without a new Shift. A close without merge leaves it in `needs_human` with close reason `pull_request_closed`.

Forgejo has no cancelled state: a cancelled job reports `failure` with the description `Has been cancelled`, and that text is how Ploeg recognizes it.

### What CI can reach on GitLab

A GitLab pipeline has the rights of the user who pushed. With a token per Run, an agent pushes as a bot that is a member of its own project only, so CI on that push cannot read a second private project: `include: project:` leaves the pipeline without jobs, and a private submodule or a clone with `CI_JOB_TOKEN` fails with "Insufficient permissions". The same pipeline passes when a person starts it.

This limit also keeps CI code that an agent wrote away from your other projects. For a repository whose CI needs a second project, choose one:

- Someone with access to both projects presses **Run pipeline** on the merge request. Read the change first: that pipeline runs the agent's code with that person's rights.
- Give the pipeline a read-only [deploy token](https://docs.gitlab.com/user/project/deploy_tokens/) of the second project as a CI/CD variable, for a submodule or a clone. An `include: project:` cannot use one.
- On a self-managed GitLab, give the second project **Internal** visibility, if every signed-in user may read it. An `include: project:` works then too.

## Keep pull requests on top of their base

A Work Item reaches review only when its pull request contained its base branch at the hand-off ([ADR-0146](../adrs/0146-a-writing-run-rebases-onto-its-base-branch-and-passes-its-repositorys-fast-check-before-review.md)). Every writer is told that its branch has to merge into the base without a conflict. How it gets there, with a rebase or a merge, is for the repository's `AGENTS.md` to say ([ADR-0234](../adrs/0234-ploeg-tells-an-agent-only-what-it-cannot-know-and-the-repository-decides-what-the-work-looks-like.md)). After it exits, the worker reads the pull request's head and base on the forge:

- The head already contains the base: nothing changes.
- The base moved and the rebase is clean: the worker rebases, runs the repository's fast check on the rebased tree, and pushes with a lease on the head it read. The summary ends with `[rebased onto <base>]`.
- The branch holds a merge in which somebody resolved a conflict, as a forge's **Resolve conflicts** button makes one: a rebase would leave that merge out and lose the resolution. The writer is told never to rebase that branch, and the worker merges the base instead. The summary ends with `[merged <base> into it]`.
- The rebase conflicts and a merge does not, because a later commit of the branch undid what conflicts: the worker merges the base, as the forge would. The summary ends with `[merged <base> into it]`.
- The merge conflicts too: the worker pushes nothing, the Run ends `stuck` naming the conflicting paths, and the Work Item goes to `needs_human`.
- The fast check fails on the result: the worker pushes nothing, and the Run ends `stuck` naming the failing command.

The result is the "Ploeg base sync" part of the Run's findings, which the comment on the pull request repeats unless the base had nothing new. Declare the fast check on a target or a project in ploegd's config file. Keep it to commands that finish in seconds to a few minutes and need no git history: the worker runs it on the rebased files without `.git`. Without one, a clean rebase is pushed and the check is recorded as skipped.

```yaml
targets:
  shop:
    repo: acme/shop
    fastCheck:
      - test -z "$(gofmt -l .)"
      - go vet ./...
teams:
  silver:
    forgeFollowUps:
      rebaseOnConflict: true
```

`rebaseOnConflict` covers conflicts that appear after the hand-off. When the review reconcile confirms a conflict on a pull request in review (two polls at one head), it queues a rebase Follow-Up on the same branch for the Team that owns it. The Follow-Up shares `maxRepairs` with failed-check repairs.

## What the agent gets

Ploeg adds no skills of its own: how to verify and how to review is for the repository to say ([ADR-0234](../adrs/0234-ploeg-tells-an-agent-only-what-it-cannot-know-and-the-repository-decides-what-the-work-looks-like.md)). In a writing and a reading Run the environment variable `PLOEG_VERIFY_SCRIPT` names a script that runs the `verify` lines, `PLOEG_FAST_CHECK_SCRIPT` names one that runs a writer's repository fast check, and the prompt lists the toolchains, the checks and the skills your registry gives the Team. Planners get none of them.

| Symptom | Cause | Fix |
| --- | --- | --- |
| The pod exits with `toolchain "<name>": ... no such file or directory` | The image volume did not mount, or `path` names a directory the image lacks | Check the image reference and the path inside the image, and that the nodes run Kubernetes 1.35 or later |
| `go test` fails with `dial tcp ... i/o timeout` | Module downloads are blocked | Follow [step 3](#3-check-dependency-downloads) |
| The pull request is open but the Work Item went back to its writer or to `needs_human` | The checks failed or were incomplete on the pushed commit; a configured plan re-opens the writing Round while fix rounds remain, otherwise the Shift closes as `checks_not_passed` | Read the "Ploeg verification" comment, fix the code or the check, and re-assign the Work Item |
| The Work Item went to `needs_human` with `ci_not_finished` | The forge's CI on the pull request's head was still running when the route's `ci.waitTimeout` ran out | Wait for CI and re-assign, or raise `ci.waitTimeout` for the repository |
| The Work Item went to `needs_human` with `ci_not_passed` | The forge's CI failed on checks the writer cannot fix: cancelled, or failing on the base branch too, and one re-run did not help | Read the message: it names each check and why it was not sent to the writer. Re-run the CI in the forge (the item returns to review when it passes on the same head), or fix the base branch or the CI and re-assign |
| The Work Item went to `needs_human` and the Run says the pull request conflicts with its base | The base branch changed the same lines and the agent could not resolve them without choosing between two behaviours | Read "Ploeg base sync" for the paths, resolve them on the branch or rebase it, and re-assign |
| The summary has no `Ploeg verification` part | The Run did not open or update a pull request, or it read rather than wrote | Only writing Runs with a pull request are verified by the worker |
| `go: downloading go1.x` then a timeout | `go.mod` asks for a newer toolchain | Set `GOTOOLCHAIN: local` and use an image at least as new as `go.mod` asks |
