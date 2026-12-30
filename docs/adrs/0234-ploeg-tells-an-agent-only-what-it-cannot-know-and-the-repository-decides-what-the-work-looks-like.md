---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# Ploeg tells an agent only what it cannot know, and the repository decides what the work looks like

## Context and Problem Statement

Fifteen merge requests that agents had made for the same five tickets were compared on 2026-12-30. The repository asks for English conventional commits and says so in its `AGENTS.md`. All 65 commits followed that. Eight of the fifteen titles did not: three were the name of the ticket and five were Dutch. Every description was longer than the 120 words Ploeg itself asked for.

The agents did what they were told. The writer's prompt had grown to 12.7 kB in three months. It said how a commit reads, "titled after the Work Item" for the pull request, which headings and which table a description has, how long it may be, how to plan, when to commit, which tests to write and to rebase and force-push. It also said that the delivery contract outranks the repository. Where the two differed, Ploeg's sentence won, and nobody in the repository had written it or could change it. A rebase with a force push went against that repository's own rules as well.

The owner's verdict on the same day: Ploeg should not say any of this. Ploeg has one job.

What does Ploeg still tell an agent, and who decides the rest?

## Decision Drivers

* A rule about the work belongs where the people who own the code can read, review and change it.
* Two sources for one rule disagree sooner or later, and the agent then follows the one that shouts.
* Ploeg must still get the work back: on the right branch, with a report it can act on.
* What keeps a customer's data in and other hosts out is not a matter of style.
* A repository without rules must still get a readable pull request.
* Instructions cost tokens on every model call and push the Work Item further away.

## Considered Options

* **Ploeg tells only facts and how to report; the repository decides what the work looks like**
* Keep the rules in the prompt and let the repository win where both speak
* Ploeg reads the repository's rules and checks titles and descriptions itself
* A setting per repository for title, headings and length

## Decision Outcome

Chosen option: "**Ploeg tells only facts and how to report; the repository decides what the work looks like**", because it leaves one place for each rule, and that place is where the code is.

1. **What Ploeg tells.** What the agent cannot find in the repository or the Work Item:
   * the Work Item, what earlier Runs and people found, the time, the model budget and the Round;
   * the branch to work on, the base to open the pull request into, the forge's API call for it, the reference and the "Follow this work" line it has to hold, and the trailers Ploeg tells its commits by;
   * what Ploeg does afterwards: it checks that the branch merges into its base without a conflict, runs the checks it was given, and continues a stopped Run from what was pushed;
   * how the agent reports that it is done, stuck or has a question;
   * two limits: nothing of a customer is copied, and no other host, repository or credential is in reach. A repository file cannot lift them.
2. **What Ploeg no longer tells.** The language, form and length of a title or description; headings and tables; how to plan, when to commit and which tests to write; whether to rebase, merge or force-push; what a reviewing agent looks at and in which order; when a lesson goes into the docs. One sentence takes their place: the repository decides, read its `AGENTS.md` and what it points to, and where it says nothing, do what its recent commits do.
3. **No skills of Ploeg.** The three embedded skills told an agent how to verify, how to review and how to read a pull request. They are gone. A repository's own skills are offered as before ([0083](0083-a-run-is-told-which-skills-bear-on-its-work-item.md)).
4. **The proof goes to Ploeg.** The writer reports `doneWhen` next to `problem` and `solution` in `outcomereport.v1`: each criterion, what proves it and where a person sees it. Ploeg keeps it per Run and shows it with the change ([0217](0217-ploeg-has-the-change-shown-after-ci-passed-and-before-a-person-is-asked-to-review.md)). A "Done when" table in the description goes first when there is one, because a repository's own job may look for its words. A repository that wants the table asks for it.
5. **A reviewer judges by the repository's rules.** It gets the title and the description of the pull request, framed as data, and the rules as they stand on the base branch. Ploeg names no order and no list of things to look at. A change to an agent instruction file stays a finding and is not approved ([0030](0030-target-repository-instructions-rank-below-the-delivery-contract.md)).
6. **Ploeg does not check the form.** No gate compares a title with a pattern. A repository that wants one has CI, which every author meets.
7. **A resolved merge stays.** On a branch that holds a merge in which somebody resolved conflicts, the prompt still says never to rebase it. That is a fact about the branch, and a rebase would throw a person's work away without a word ([0146](0146-a-writing-run-rebases-onto-its-base-branch-and-passes-its-repositorys-fast-check-before-review.md)).
8. **A Claude Code session names its own pull request.** It pushes and opens nothing itself, so it reports `title` and `description`, and the runner opens the pull request with them. The Work Item's title is used only when it reports none.

This amends 0035 and 0083 (the embedded skills), 0042 (the account no longer has to stand in the pull request), 0133 (advice on planning and committing), 0146 (the instruction to rebase) and 0212 (the lasting lesson). What those records decide about the worker and ploegd stands. The worker still brings a branch that merges cleanly up to date by itself.

### Consequences

* Good, because a title follows the rule its repository wrote down, and changing the rule is a pull request there.
* Good, because the writer's prompt halves: 12.7 to 6.3 kB for a first Round, and 7.7 to 5.9 kB for a reviewer.
* Good, because a person's repository rules now reach the pull request's text and its history too, which Ploeg's sentences used to overrule.
* Bad, because pull requests of different repositories look different. That is the intent, and Ploeg's own consumers read `problem`, `solution` and `doneWhen` from the report, which has one form.
* Bad, because a repository that says nothing about its pull requests gets what the agent makes of its recent commits.
* Bad, because a repository whose CI job reads the "Done when" table has to ask for it in its own `AGENTS.md` before it gets this version.
* Bad, because a branch with a conflict may reach a person more often: the prompt names the result and not the commands.
* Neutral, because Ploeg cannot prove that an agent read the rules. The reviewer, the repository's CI and the person who merges do that, as for any author.

### Confirmation

* `go test ./pkg/taskprompt/`, `facts_test.go`: no prompt says anything about the form of a title, description, commit, plan or test, or about rebasing; each says that the repository decides; each stays under its size; the proof goes to Ploeg; a reviewer sees the title and description as framed data.
* `go test ./pkg/worker/`: the title and description are read on Forgejo, GitHub and GitLab (`delivery_test.go`), a reviewer's prompt holds them and its rules come from the base branch (`review_instructions_test.go`), and a resolved merge is named (`resolved_merge_test.go`).
* `go test ./pkg/shiftengine/`, `change_proof_test.go`: a person sees the writer's criteria when the description has no table, and the table when it has one.
* `go test ./pkg/harness/...`: `doneWhen` survives every adapter and a badly written row costs that row only, and the runner's hook takes the title the session wrote.
* In production, not yet confirmed: the ticket whose merge request was named after it, built again with this version, gets a title in the repository's own form.

## Pros and Cons of the Options

### Keep the rules in the prompt and let the repository win where both speak

* Good, because a repository without rules gets Ploeg's.
* Bad, because the agent has to find out for each sentence whether the repository says otherwise, and the fifteen merge requests show which one it follows.
* Bad, because every new wish lands in a prompt that only Ploeg's authors can change.

### Ploeg reads the repository's rules and checks titles and descriptions itself

* Good, because a wrong title would not reach a person.
* Bad, because rules are written in prose and differ per repository, so Ploeg would guess at them.
* Bad, because it repeats what a commit linter in CI does, for agents only.

### A setting per repository for title, headings and length

* Good, because it is exact.
* Bad, because the same rule then stands in the repository and in Ploeg, and the second copy goes stale.

## Re-evaluation triggers

* Twenty pull requests were made with this version: count the titles that miss their repository's written rule, and the Work Items that ended stuck on a conflict.
* A repository without an `AGENTS.md` gets pull requests its people cannot read.
* An agent copies a customer's data or leaves its branch although the prompt forbids it.
* Somebody proposes a new sentence about the work itself for the prompt. It belongs in a repository, or this record is replaced.

## More Information

* The request: the owner, 2026-12-30, after the comparison above.
* Code: [prompt.go](../../pkg/taskprompt/prompt.go), [writer.go](../../pkg/taskprompt/writer.go), [reader.go](../../pkg/taskprompt/reader.go) and [the report's contract](../contracts/outcomereport.v1.schema.json).
* Related: [0011](0011-the-pull-request-is-the-blackboard.md), [0018](0018-the-outcome-drop-box-is-every-harnesss-return-path.md), [0084](0084-a-claude-code-run-can-execute-in-a-teams-self-hosted-claude-environment.md), [0109](0109-a-pull-request-someone-else-opened-is-read-by-a-team-on-the-pull-request.md).
