package shiftengine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type threadedForge struct {
	*fakeForge
	repliedTo []string
	gone      []string
}

func (f *threadedForge) AcknowledgeComment(context.Context, string, int, string) error { return nil }

func (f *threadedForge) AnswerComments(ctx context.Context, repo string, pr int, answers []provider.CommentAnswer) ([]string, error) {
	var answered []string
	for _, a := range answers {
		if slices.Contains(f.gone, a.CommentID) {
			continue
		}
		if err := f.Comment(ctx, repo, pr, a.Body); err != nil {
			return answered, err
		}
		answered = append(answered, a.CommentID)
	}
	f.repliedTo = append(f.repliedTo, answered...)
	return answered, nil
}

const askedOnPullRequest = 47

func writes(t *testing.T, id int64, comment, person, text string, calls bool) {
	t.Helper()
	ctx := context.Background()
	if err := testStore.RecordReviewComment(ctx, store.ReviewComment{WorkItemID: id, Provider: "webgrip", Repo: "webgrip/ploeg",
		PR: askedOnPullRequest, Author: person, Body: text, CommentID: comment}); err != nil {
		t.Fatal(err)
	}
	if !calls {
		return
	}
	if _, err := testStore.RecordChangesRequested(ctx, store.ChangesRequested{WorkItemID: id, Provider: "webgrip", Repo: "webgrip/ploeg",
		PR: askedOnPullRequest, Reviewer: person, ReviewID: store.CommentRequestPrefix + comment}); err != nil {
		t.Fatal(err)
	}
}

func calledBack(t *testing.T, externalID string, ask func(id int64)) (*Engine, store.ShiftInfo, store.RunReport, *threadedForge) {
	t.Helper()
	ctx := context.Background()
	e := newEngine(reviewPlan())
	e.SentBackByReview = func(string) bool { return true }
	id, fake := usageReportEnv(t, e, externalID)
	e.UsageReport = false
	forge := &threadedForge{fakeForge: fake}
	e.Forges = map[string]provider.ForgeProvider{"webgrip": forge}
	finish := func(role string, outcome work.Outcome, verdict string) {
		t.Helper()
		run, err := testStore.ClaimRole(ctx, "bronze", role, time.Minute, 3)
		if err != nil {
			t.Fatal(err)
		}
		links := []string{"https://forgejo.webgrip.dev/webgrip/ploeg/pulls/47"}
		if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(outcome, "done", "", links, nil, nil).WithVerdict(verdict)); err != nil {
			t.Fatal(err)
		}
	}
	finish("builder", work.OutcomePROpened, "")
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	finish("reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	fake.comments = nil

	ask(id)
	item, err := testStore.WorkItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureShift(ctx, id, item); err != nil {
		t.Fatal(err)
	}
	finish("builder", work.OutcomePRUpdated, "")
	si, err := testStore.LiveShiftForItem(ctx, id)
	if err != nil || si == nil {
		t.Fatalf("no live shift: %v", err)
	}
	reports, err := testStore.RoundReports(ctx, si.ID)
	if err != nil || len(reports) != 1 {
		t.Fatalf("reports = %+v (%v), want the one of the writer", reports, err)
	}
	return e, *si, reports[0], forge
}

func TestAnAgentAnswersUnderTheCommentsItWasGiven(t *testing.T) {
	ctx := context.Background()
	e, si, writer, forge := calledBack(t, "996", func(id int64) {
		writes(t, id, "1801", "dana", "/ploeg make this 9.50", true)
		writes(t, id, "1802", "sam", "Why 21%?", false)
	})
	writer.Delivery = &harness.Delivery{Number: 47, Repository: "webgrip/ploeg", HeadBefore: "1111aaaa", Head: "2222bbbbccccdddd"}
	writer.CommentAnswers = []harness.CommentAnswer{{CommentID: "1801", Answer: "It is 9.50 now. @everyone"}, {CommentID: "1802", Answer: "That is the rate for tools."},
		{CommentID: "7777", Answer: "Nobody gave me this one."}}

	e.publishRound(ctx, si, []store.RunReport{writer}, si.Round)

	if want := []string{"1801", "1802"}; !slices.Equal(forge.repliedTo, want) {
		t.Fatalf("answered under %q, want %q: only comments the Run was briefed with", forge.repliedTo, want)
	}
	got := forge.commentsMatching(answerMarker(si.ID, "1801"))
	if len(got) != 1 {
		t.Fatalf("answers = %+v, want one that carries its marker", forge.comments)
	}
	for _, want := range []string{"\n\n> It is 9.50 now. ", "for the builder, with commit 2222bbbbcccc.", "Reply in a review, or start your reply with `/ploeg`"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("answer = %q, want it to hold %q", got[0], want)
		}
	}
	if strings.Contains(got[0], " @everyone") {
		t.Errorf("answer = %q, want an agent's words to mention nobody", got[0])
	}

	e.publishRound(ctx, si, []store.RunReport{writer}, si.Round)
	if len(forge.repliedTo) != 2 || len(forge.edits) != 0 {
		t.Errorf("a second evaluation answered %q and edited %v, want nothing new", forge.repliedTo, forge.edits)
	}

	writer.CommentAnswers[0].Answer = "It is 9.50 now, and 19.00 for two."
	e.publishRound(ctx, si, []store.RunReport{writer}, si.Round)
	if got := forge.commentsMatching(answerMarker(si.ID, "1801")); len(got) != 1 || !strings.Contains(got[0], "19.00 for two") || len(forge.repliedTo) != 2 {
		t.Errorf("after another answer the thread holds %q, want the first one edited", got)
	}
}

func TestAPersonWhoGotAnAnswerUnderEveryCommentIsToldNothingTwice(t *testing.T) {
	one := harness.CommentAnswer{CommentID: "1801", Answer: "The brief says 8.50."}
	two := harness.CommentAnswer{CommentID: "1802", Answer: "That is the rate for tools."}
	for name, tc := range map[string]struct {
		answers []harness.CommentAnswer
		outcome work.Outcome
		gone    string
		verdict string
		told    bool
	}{
		"both answered":                        {answers: []harness.CommentAnswer{one, two}, outcome: work.OutcomeNoChangeNeeded},
		"one left out":                         {answers: []harness.CommentAnswer{one}, outcome: work.OutcomeNoChangeNeeded, told: true},
		"none answered":                        {outcome: work.OutcomeNoChangeNeeded, told: true},
		"one the forge could not answer":       {answers: []harness.CommentAnswer{one, two}, outcome: work.OutcomeNoChangeNeeded, gone: "1802", told: true},
		"the agent gave up all the same":       {answers: []harness.CommentAnswer{one, two}, outcome: work.OutcomeStuck, told: true},
		"a verdict with words of its own next": {answers: []harness.CommentAnswer{one, two}, outcome: work.OutcomeNoChangeNeeded, verdict: "Also shorten the text.", told: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, si, writer, forge := calledBack(t, "996", func(id int64) {
				writes(t, id, "1801", "dana", "/ploeg make this 9.50", true)
				writes(t, id, "1802", "dana", "Why 21%?", false)
				if tc.verdict != "" {
					if _, err := testStore.RecordChangesRequested(context.Background(), store.ChangesRequested{WorkItemID: id, Provider: "webgrip",
						Repo: "webgrip/ploeg", PR: askedOnPullRequest, Reviewer: "dana", ReviewID: "9", Body: tc.verdict}); err != nil {
						t.Fatal(err)
					}
				}
			})
			writer.Outcome, writer.Summary, writer.CommentAnswers, forge.gone = string(tc.outcome), "Nothing to do.", tc.answers, []string{tc.gone}

			e.publishRound(context.Background(), si, []store.RunReport{writer}, si.Round)

			if got := forge.commentsMatching(findingsMarker(writer.RunID)); (len(got) == 1) != tc.told {
				t.Errorf("comments next to the answers = %q, want one = %v", got, tc.told)
			}
		})
	}
}

func TestAForgeThatTakesNoAnswerUnderACommentGetsNone(t *testing.T) {
	e, si, writer, forge := calledBack(t, "996", func(id int64) { writes(t, id, "1801", "dana", "/ploeg make this 9.50", true) })
	e.Forges = map[string]provider.ForgeProvider{"webgrip": forge.fakeForge}
	writer.Outcome, writer.Summary = string(work.OutcomeNoChangeNeeded), "The brief says 8.50."
	writer.CommentAnswers = []harness.CommentAnswer{{CommentID: "1801", Answer: "The brief says 8.50."}}

	e.publishRound(context.Background(), si, []store.RunReport{writer}, si.Round)

	if got := forge.commentsMatching(findingsMarker(writer.RunID)); len(got) != 1 || len(forge.comments) != 1 {
		t.Errorf("comments = %+v, want the one that says nothing changed", forge.comments)
	}
}

func TestOnlyAWriterAnswersComments(t *testing.T) {
	ctx := context.Background()
	e := newEngine(reviewPlan())
	id, _ := usageReportEnv(t, e, "997")
	said := []harness.CommentAnswer{{CommentID: "1801", Answer: "It is 9.50 now."}}
	for _, role := range []string{"builder", "reviewer"} {
		run, err := testStore.ClaimRole(ctx, "bronze", role, time.Minute, 3)
		if err != nil {
			t.Fatal(err)
		}
		outcome := map[string]work.Outcome{"builder": work.OutcomePROpened, "reviewer": work.OutcomeNoChangeNeeded}[role]
		report := store.Report(outcome, "done", "", []string{"https://forgejo.webgrip.dev/webgrip/ploeg/pulls/47"}, nil, nil).
			WithVerdict(harness.VerdictRequestChanges).WithCommentAnswers(said)
		if _, err := testStore.ReportOutcome(ctx, run.RunToken, report); err != nil {
			t.Fatal(err)
		}
		if role == "builder" {
			if err := e.EvaluateItem(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	si, err := testStore.LiveShiftForItem(ctx, id)
	if err != nil || si == nil {
		t.Fatalf("no live shift: %v", err)
	}
	reports, err := testStore.RoundReports(ctx, si.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reports {
		if kept := slices.Equal(r.CommentAnswers, said); kept != r.Writes {
			t.Errorf("answers of the %s kept = %v, want only a writer's", r.Role, kept)
		}
	}
}
