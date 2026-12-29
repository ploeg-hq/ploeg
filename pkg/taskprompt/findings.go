package taskprompt

import (
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/boardview"
	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// writeReviewFindings and writeQuestions render the findings by id and the
// questions of ADR-0121 as sections of the board view, each within its own
// budget (ADR-0124).
func writeReviewFindings(b *strings.Builder, findings []harness.BriefedFinding, writes bool) {
	text, _ := boardview.ReviewFindings(findings, writes)
	b.WriteString(text)
}

func writeQuestions(b *strings.Builder, questions []harness.BriefedQuestion, writes bool) {
	text, _ := boardview.Questions(questions, writes)
	b.WriteString(text)
}

// writeBlackboardContract tells the agent how to report findings by id,
// answers and questions in the outcome file (ADR-0121).
func writeBlackboardContract(b *strings.Builder, spec harness.TaskSpec, writes bool) {
	if writes {
		if len(spec.ReviewFindings) > 0 {
			b.WriteString(`- Answer every finding under "Review findings to answer" in the same file:

      "findingAnswers": [
        {"findingId": "<id>", "status": "fixed"},
        {"findingId": "<id>", "status": "disagree", "reason": "<why the code is right as it is>"}
      ]

  status is one of: fixed (you changed the code so it no longer applies),
  disagree (you did not change it; the reason is required), out_of_scope
  (it belongs to other work), deferred (it should be done, later). The next
  reviewer reads your answers; a finding you leave out is shown as
  unanswered.
`)
		}
		if slices.ContainsFunc(spec.Briefing, func(f harness.Finding) bool { return len(f.CommentIDs) > 0 }) {
			b.WriteString(`- Answer every comment under "human comments on pull request" that has an id
  ("comment <id>"), in the same file:

      "commentAnswers": [{"commentId": "<id>", "answer": "<one to three sentences>"}]

  Ploeg puts each answer under that comment, where its author reads it. Say
  what you changed for it, answer the question it asks, or say why you changed
  nothing. Write in the language of the comment. Leave out what the author
  already knows, such as their own words, and promise no later work. A comment
  you leave out gets no answer.
`)
		}
	} else {
		b.WriteString(`- Next to the findings prose, list each finding in "findingItems", so the
  writer can answer it by id:

      "findingItems": [
        {"severity": "blocking", "title": "<one line>", "body": "<what and why>",
         "path": "<file>", "line": 42}
      ]

  severity is blocking (must change before merge), should_fix or nit. Leave
  out "id" for a new finding; Ploeg assigns it. To raise an earlier finding
  again because its answer does not settle it, give its "id".
`)
	}
	b.WriteString(`- When you cannot go on without a decision you must not guess, ask instead
  in the same file, at most five questions:

      "questions": [{"to": "person",
        "text": "<one short question>",
        "background": "<why you ask, with the files and code it is about>",
        "options": [
          {"answer": "<one answer>", "consequence": "<what then happens>", "advised": true},
          {"answer": "<another answer>", "consequence": "<what then happens>"}
        ]}]

  "to" is person (a person must decide: the Work Item stops and waits for the
  answer), reviewer (the next reviewer answers it) or next_run (the next Run
  answers it). Ask only what the Work Item, the code and the briefing cannot
  tell you. What a person answered under "Questions asked earlier" is decided,
  also where the text of the Work Item still says something else: go by the
  answer and do not ask it again.
  A person who does not read code chooses in a few seconds. So write "text",
  "answer" and "consequence" in everyday words about what users of the product
  notice: no file names, class names or code, those go in "background". Give
  two to four options, each a complete answer, and set "advised" on the one
  you would choose. Leave "options" out only when the answer is not a choice.
`)
	b.WriteString(languageOfTheTask(writes))
	if answerable(spec.Questions, writes) {
		b.WriteString(`- Answer the unanswered questions under "Questions asked earlier" that you
  can, in the same file:

      "questionAnswers": [{"questionId": "<id>", "answer": "<your answer>"}]
`)
	}
}

// languageOfTheTask asks for the text the people of the tracker read in the
// language they wrote the Work Item in. Without it an agent explains itself in
// the language of these instructions.
func languageOfTheTask(writes bool) string {
	if writes {
		return `- Write what the people of the tracker read in the language the Work Item's
  title and description are written in, unless the repository's own
  instructions name another one: the first part of the problem and of the
  solution, a question for a person and a stuckReason. Everything else, such
  as code, commits and the lines for developers, follows the repository.
`
	}
	return `- Write what the people of the tracker read in the language the Work Item's
  title and description are written in, unless the repository's own
  instructions name another one: a question for a person and a stuckReason.
  Everything else follows the repository.
`
}

func answerable(questions []harness.BriefedQuestion, writes bool) bool {
	for _, q := range questions {
		if q.AnsweredBy == "" && (q.To == harness.AskNextRun || (q.To == harness.AskReviewer && !writes)) {
			return true
		}
	}
	return false
}
