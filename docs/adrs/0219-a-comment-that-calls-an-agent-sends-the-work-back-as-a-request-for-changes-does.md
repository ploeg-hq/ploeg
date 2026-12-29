---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A comment that calls an agent sends the work back as a request for changes does

## Context and Problem Statement

A person who is not satisfied with an agent's pull request writes that down where they see it: in a comment on a line, or under the pull request. Ploeg keeps that comment for the next Run and starts nobody. Only the forge's own "Request changes" starts an agent ([ADR-0151](0151-a-request-for-changes-sends-work-back-only-from-a-named-or-writing-reviewer-and-only-up-to-a-cap.md)). Whoever does not know that writes a comment, sees nothing happen, and waits.

GitLab makes it worse. "Request changes" is only offered to a reviewer who may approve, stands behind a review that must be started and submitted, and turns into a plain comment without a word for anyone else.

Other products start their agent on a comment that names it: [GitHub Copilot](https://docs.github.com/en/copilot/how-tos/use-copilot-agents/cloud-agent/use-cloud-agent-on-github), [GitLab Duo](https://docs.gitlab.com/user/project/merge_requests/developer/) and [Devin](https://docs.devin.ai/integrations/gh). Copilot and [Jules](https://jules.google/docs/changelog/2025-09-23) put 👀 on the comment at once, so its author knows that it was heard long before the agent answers.

Which comments start an agent, for whom, what does the author see, and where does the answer stand?

## Decision Drivers

* Giving feedback must cost a person less than approving does, or they stop giving it.
* A comment two people write to each other must not start paid work.
* Who may spend a Team's money, and how often, was decided in ADR-0151 and does not change with the way somebody asks.
* One review that asks for five things is one round of work, not five.
* A person who asked must see within seconds whether an agent has it.

## Considered Options

* **A comment that calls the agent by name or with `/ploeg` counts as a request for changes**
* Every comment by a person who may send work back starts an agent
* A model decides which comment is meant for an agent
* A label or an emoji on the pull request starts an agent

## Decision Outcome

Chosen option: "**a comment that calls the agent by name or with `/ploeg` counts as a request for changes**", because it lets a person ask in the words and the place they already use, and it leaves everything ADR-0151 settled as it is.

1. **What calls an agent.** A line of the comment starts with `/ploeg`, or the comment mentions an account Ploeg acts as: a configured one, the service account of a connection, or the program's account that opened the pull request, which on GitLab is another one for every Run ([ADR-0203](0203-a-gitlab-forge-connection-is-a-group-service-account-that-mints-a-project-token-per-run.md)). Quoted lines and code call nobody. `@ploeg` is not a call: on a public forge that name can belong to a stranger, who would get mail.
2. **For whom.** The same switch (`reworkOnChangesRequested`), the same people and the same `maxReworks` as a request for changes. A call by anyone else is refused and audited, and gets no answer.
3. **What the agent gets.** Everything that person wrote on the pull request since somebody else last pushed, with the line each comment stands on. It is told to do what is asked, to answer a question without changing code for it, and to ask when it cannot tell what is wanted.
4. **One review, one round.** A request joins a writing Run that has it anyway: one nobody claimed yet, or one that started with that comment in its briefing. A verdict without words of its own joins the Run that works on the same person's call of less than a minute before. A call that comes while an agent already works on something else gets a round after it.
5. **What the author sees.** Ploeg puts 👀 on each comment an agent gets, where the forge can. When nobody starts, because the work is finished, waits for a person or reached its cap, it says so on the pull request once, as it does for a request for changes. There, 👀 stays away.
6. **Where the answer stands.** Under the comment itself, where the forge takes a reply. The writing Run gets the forge's id with each comment and answers them one by one in `commentAnswers`: what it changed, the answer to a question, or why it changed nothing. Ploeg posts each answer in the thread of its comment, quoted, with the commit it came with, and only under a comment that Run was briefed with. A later Round of the same Shift edits its answer instead of writing another, so one question mails its author once. Ploeg resolves no thread: whoever wrote a comment decides whether it is settled. When every comment of a person got its answer and nothing changed, the separate comment that nothing changed is left out.
7. **An edit.** A comment that calls an agent only after an edit starts one. A comment that already called one does not call again when its author corrects it: the new text goes to the next Run.

GitLab reports every comment and takes a reply to any of them, so there a loose comment is enough. GitHub and Forgejo tell Ploeg about reviews only, so there the call has to stand in the text of a review submitted as "Comment". The report on the pull request says which of the two holds.

### Consequences

* Good, because feedback on one line starts an agent without a review, a verdict or the right to approve.
* Good, because a person reads the answer where they asked, and a question gets one without a change.
* Good, because it adds no setting. The wire gains two optional fields, which an older worker ignores.
* Good, because the round that a comment and a verdict of one review used to cost twice is now one.
* Bad, because a person has to know `/ploeg`. The report on every pull request says it, and mentioning the account that opened the pull request works too.
* Bad, because a review bot that a Team lists in `reworkReviewers` and that mentions the author of a pull request now starts an agent with that. `maxReworks` bounds it, and an unlisted bot starts nobody.
* Bad, because approving takes a call back, as it does a request for changes. A person who calls an agent and approves in the same review gets no agent when the approval arrives before one started.
* Bad, because an agent's answer is its own account. It can say that something is done that is not; the commit next to it and the review Round are the check.
* Neutral, because on GitHub and Forgejo the answer stays in one comment of its own: what Ploeg hears there is a review, and a review takes no reply.

### Confirmation

* `go test ./pkg/httpapi/ -run 'Call|OneReview'` states which comments call an agent and which do not, that a stranger's call is refused, that one review is one round in seven orders of arrival, that a call during a Run gets the next one, and that a call that starts nobody is answered once.
* `go test ./pkg/provider/gitlab/ -run Acknowledge` pins the emoji and that marking a comment twice is no error.
* `go test ./pkg/shiftengine/ -run 'AnswersUnder|GotAnAnswer|TakesNoAnswer'`, `go test ./pkg/provider/gitlab/ -run AnswerComments` and `go test ./pkg/httpapi/ -run 'AnswersUnder|OfferedForAnAnswer'` pin that an answer lands in the thread of its comment and nowhere else, that a second evaluation posts nothing and a later Round edits, that Ploeg does not hear its own answer as a call, and when the separate comment stays.
* `go test ./pkg/shiftengine/ -run SaysWhatStarts` pins what the pull request tells a reviewer on each kind of forge.

## Pros and Cons of the Options

### Every comment by a person who may send work back starts an agent

* Good, because nobody has to learn anything. Devin does it on its own pull requests.
* Bad, because two people who discuss a change pay for a Run with every sentence, and reach `maxReworks` before they agree.

### A model decides which comment is meant for an agent

* Good, because plain language is enough.
* Bad, because a wrong "no" is the silence this record removes, and a wrong "yes" is money.
* Bad, because every comment on every pull request then costs a model call and leaves the installation with it.

### A label or an emoji on the pull request starts an agent

* Good, because it needs no text to be recognised.
* Bad, because it is a second step after the comment, the same obstacle as "Request changes".

## Re-evaluation triggers

* A month in which more than one in five calls is answered with "No agent starts", or people write comments that call nobody and then ask why nothing happened.
* GitHub or Forgejo comments outside a review are heard, so rule 1 can be the same on every forge.
* A review bot's mention starts an agent that no person wanted.
* People resolve threads whose answer is wrong, or ask the same thing again under it, more than once in ten answers.

## More Information

* 2026-12-29: written after the owner asked to give feedback on an agent's pull request in the pull request itself and to have it picked up at once.
* Extends [ADR-0151](0151-a-request-for-changes-sends-work-back-only-from-a-named-or-writing-reviewer-and-only-up-to-a-cap.md), whose rules on who and how often are unchanged.
* Code: `callsAgent` in `pkg/httpapi/agent_called.go`, `joinWritingRun` in `pkg/store/followup.go`, `AcknowledgeComment` in `pkg/provider/gitlab/comment_ack.go`, `answerComments` in `pkg/shiftengine/comment_answers.go` and `AnswerComments` in `pkg/provider/gitlab/comment_answer.go`.
* GitLab: [add a note to a merge request thread](https://docs.gitlab.com/api/discussions/#add-note-to-a-merge-request-thread), which also makes a thread of a single comment.
