---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A pull request on a repository registered at runtime is read once it is quiet, with the review threads on it in view, and silently for as long as the operator wants

## Context and Problem Statement

[ADR-0109](0109-a-pull-request-someone-else-opened-is-read-by-a-team-on-the-pull-request.md) lets a Team read the open pull requests of listed authors, and was built for a dependency bot. Its route sits on a static target, `targets.<key>.readPullRequests`. A repository that somebody registers at runtime ([ADR-0193](0193-a-proven-operator-registers-a-work-target-at-runtime-only-for-a-repository-ploegs-forge-connection-was-granted.md)) has no such entry, so nobody can route its pull requests. Adding a static entry next to it is no way out: the static target wins, the runtime target becomes `shadowed`, and no runtime connection acts on the repository any more. That takes away the credentials of every Team that works there.

The pull requests people open also differ from a bot's. A person pushes several times in an hour, and the title stays the same. Checks and a review bot answer some minutes after a push. By then there are review threads of the bot and of colleagues, and the person who merges wants to know which of them are right. A reader that starts at once reads a head that is about to change, does not know the threads, and says again what stands there already.

And a comment on a colleague's pull request costs that colleague time, also when it is wrong. An operator needs to see what a reader finds before anybody else does.

How does a Team read the pull requests people open on a repository registered at runtime, at a moment that is worth it, next to the reviews already on it, without posting before its readings have proven themselves?

## Decision Drivers

* The runtime target keeps working: its connection mints every credential, as [ADR-0193](0193-a-proven-operator-registers-a-work-target-at-runtime-only-for-a-repository-ploegs-forge-connection-was-granted.md) says.
* Ploeg names no review bot ([ADR-0077](0077-ploeg-knows-work-sources-and-change-destinations-never-vendors.md)).
* A reader never writes to the author's branch, resolves no thread and approves nothing on the forge. A person merges.
* A Run and a later replay of its briefing show the same text ([ADR-0124](0124-agents-communicate-through-a-blackboard-of-four-owned-sources-that-ploeg-reads-at-a-version-vector.md)).
* The routes that exist keep doing what they do.

## Considered Options

* **The same route under `targetRegistration.readPullRequests`, with a wait for quiet, the review threads in the briefing and a silent switch**
* A static target entry for the repository
* An API with which an operator consumer sets the route on a runtime target
* The reading of [ADR-0227](0227-a-person-does-a-work-item-themselves-and-ploeg-reads-their-pull-request-on-it.md), which a person starts for a Work Item they do themselves
* A shadow reader ([ADR-0096](0096-a-shadow-reader-records-its-verdict-and-never-acts.md)) instead of a silent switch

## Decision Outcome

Chosen option: "**the same route under `targetRegistration.readPullRequests`, with a wait for quiet, the review threads in the briefing and a silent switch**", because it adds one place for the route and three facts about the reading, and leaves the reading Run, its Shift and its limits as they are.

1. **Where the route sits.** `targetRegistration.readPullRequests` lists routes with the fields of ADR-0109 plus `repository`, the full path, and optionally `forge`, the instance id. A route takes effect while an active runtime target works in that repository and never registers one. ploegd resolves it at every reconcile and every webhook, so a target that is registered, moved, shadowed or removed counts from then on. ploegd refuses to start on a route whose repository is a static target or is in `exclude`.
2. **When it reads.** `quietFor`, on either kind of route, waits until the forge says that nothing changed on the pull request for that long and no check on its head is still running. A review bot that reports a commit status is such a check, so Ploeg waits for it without knowing its name. A check that never finishes holds the reading back for the CI wait timeout of [ADR-0119](0119-a-pull-request-is-ready-for-review-only-when-the-forges-ci-passed-on-its-head.md), 60 minutes. A webhook starts nothing on such a route, because the event itself is what broke the quiet.
3. **When it reads again.** With `quietFor`, a new head or a review thread that somebody other than the author started is a reason to read again, up to `maxReviewsPerPullRequest`. A new title is not. Without `quietFor` the rule of ADR-0109 stands: read at once, and again when the title changed.
4. **The threads in view.** The first claim of a reading Shift reads the head and, on a forge that implements `provider.ReviewThreadReader`, the review threads. Ploeg keeps them with the Shift in `pull_request_readings`, so the Shift's other readers and a replay see the same. The briefing holds them as untrusted text, open ones first and resolved ones marked, without hidden comments and collapsed blocks, up to 24 KiB beside the findings. It says how many did not fit, or that they could not be read. GitLab implements the reader. A comment nobody can resolve is left out.
5. **The judgement.** The reader's contract asks for a table with one row per thread: a link, a verdict (holds, does not hold, already fixed, cannot tell) and a sentence that names the line that shows it. The table is part of the reader's findings. Ploeg answers and resolves no thread.
6. **Silent.** `silent: true`, on either kind of route, is kept on the Work Item when the reading is queued. Ploeg then posts nothing on the pull request: no findings, no usage report, no notice. The findings stay in the operator reads. A reading that finished settles `done`, whatever its verdict, because nobody has to act on it. One whose reader failed, asked a question or ran out of budget settles `needs_human`.
7. **A leak closes nobody's pull request.** After a Run that leaked a credential Ploeg closes the pull requests of the Shift's branch ([ADR-0105](0105-a-credential-leak-parks-the-work-item-and-closes-its-pull-request.md)). A Shift that only reads pushed nothing to that branch, so it now closes nothing and only parks its Work Item. This also holds for ADR-0227.

### Consequences

* Good, because one route shape serves static and runtime targets, and a Team that works in the repository keeps its connection.
* Good, because the reader judges the threads against the code, so the person who merges reads one table and not two reviews next to each other.
* Good, because the quality of the readings can be measured on real pull requests before a colleague sees one.
* Bad, because the route is configuration of the installation: whoever registers the repository cannot switch the reading on. Accepted while there is one operator who does both.
* Bad, because a route whose repository is misspelled or not registered yet reads nothing and says so nowhere but in the log line at boot.
* Bad, because `quietFor` is checked at the review reconcile interval, so a reading starts up to one interval later than the quiet allows.
* Bad, because Ploeg keeps the text of review threads in its database for as long as the Shift.
* Bad, because a second reading does not see the report of the first one, and can contradict it.

### Confirmation

* `go test ./pkg/httpapi/` — `TestAPullRequestOnARepositoryRegisteredAtRuntimeIsReadWithTheReviewThreadsOnIt` (nothing before the registration, a claim on the author's branch after it, the threads in the briefing and in its replay, nothing posted, `done`), `TestAPullRequestIsReadAgainAfterANewHeadOrAThreadOfSomebodyElseOnly`, `TestReviewThreadsThatDoNotFitAreCountedForTheReader`, `TestAReaderHearsWhenTheReviewThreadsCouldNotBeRead`, `TestVisibleTextIsWhatAPersonSeesBeforeOpeningAnything`.
* `go test ./pkg/shiftengine/` — `TestAQuietRouteWaitsForThePullRequestAndItsChecks`, `TestAReaderThatLeaksACredentialClosesNobodysPullRequest`, and the tests of ADR-0109 unchanged.
* `go test ./pkg/config/` — `TestRegisteredPullRequestReads_CoverTheRepositoryOnEveryForgeOrTheOneNamed`, `TestRegisteredPullRequestReads_RefuseARouteThatCanNeverRead`.
* `go test ./pkg/provider/gitlab/` — `TestReviewThreads_ReadsEveryPageAndLeavesOutWhatNobodyCanResolve`.
* Live, not done yet: a silent route on a registered GitLab repository gives a Work Item with the reader's table in the operator reads and no new comment on the merge request.

## Pros and Cons of the Options

### A static target entry for the repository

* Good, because it needs no change to Ploeg.
* Bad, because it turns the runtime target off. A test on 2026-12-30 registered a GitLab repository, added a static target for it and rebuilt: the state went from `active` to `shadowed`, the acting connection was empty and listing its merge requests failed with `no runtime forge connection acts on the repository`.

### An API on the runtime target

* Good, because whoever registers a repository could route its pull requests in the same place, without a release of the configuration.
* Bad, because it needs an endpoint, a contract, a revision, an audit trail, a right for the consumer and a screen, before anybody has read the first report. The route under `targetRegistration` does not stand in its way.

### The reading of ADR-0227

* Good, because the reader knows the Work Item, so it can tell whether the pull request does what was asked.
* Bad, because a person has to say for each Work Item that they do it themselves, and only work that has a Work Item is read. ADR-0227 is also still proposed. The two can stand next to each other.

### A shadow reader

* Good, because it exists, and its findings are stored and never posted.
* Bad, because a Round needs an acting reader next to it, and the acting one posts.

### A field in the outcome for the verdict on each thread

* Good, because an application could count and filter the verdicts.
* Bad, because it needs a new version of the outcome contract, a table and a screen, while a person reads the table as it is. It comes back when somebody wants to count.

## Re-evaluation triggers

* The first silent readings have been judged by a person: the route starts to post, gets another model or instruction, or goes.
* Whoever registers a repository asks to switch the reading on themselves.
* A route on Forgejo or GitHub needs the review threads.
* Two readings of one pull request contradict each other, so the second one needs the report of the first.
* Somebody wants to count the verdicts on threads.
* A pull request reaches `maxReviewsPerPullRequest` before its last push in more than one in five cases.

## More Information

* Migration `pkg/store/migrations/0133_pull_request_readings.sql`. Configuration in [the configuration reference](../reference/configuration.md) (`config`), operating it in [Read pull requests others open](../how-to/read-pull-requests-others-open.md).
* The skill `ploeg-read-a-pull-request` went with [ADR-0234](0234-ploeg-tells-an-agent-only-what-it-cannot-know-and-the-repository-decides-what-the-work-looks-like.md), so the contract alone asks for the judgement of the threads.
* 2026-12-30: the owner chose the route in the configuration file, the wait of ten minutes with at most three readings, the table in the reader's own report, and a silent start.
* Checked on 2026-12-30 on 60 open merge requests of one GitLab project: in none was a person's or a bot's comment newer than the merge request's `updated_at`. Only GitLab's own notes were, such as a mention in another merge request.
* Related: [ADR-0010](0010-shift-owns-the-item-lease-owns-the-branch.md), [ADR-0011](0011-the-pull-request-is-the-blackboard.md), [ADR-0213](0213-an-installation-names-the-repositories-no-runtime-target-may-work-in.md).
