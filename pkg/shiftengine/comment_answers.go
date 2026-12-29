package shiftengine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

const answersSlotKey = "comment-answers"

// answeredComments is which comments of people got an answer of their own, by
// the forge's id.
type answeredComments map[string]bool

// answerComments puts what the writing Runs of the round answered under the
// comments they answer, where the person who asked looks first. The person who
// wrote a comment settles it: Ploeg resolves no thread.
//
// Only a comment the Run was briefed with gets an answer, so an agent cannot
// write anywhere else on the pull request. A later Round of the same Shift
// edits its answer in place, which mails nobody a second time.
func (e *Engine) answerComments(ctx context.Context, si store.ShiftInfo, reports []store.RunReport, round int) answeredComments {
	type answer struct {
		run  store.RunReport
		text string
	}
	answers := map[string]answer{}
	for _, r := range reports {
		if r.Round != round || !r.Writes || r.Shadow || takenOver(r) {
			continue
		}
		for _, a := range r.CommentAnswers {
			answers[a.CommentID] = answer{run: r, text: a.Answer}
		}
	}
	if len(answers) == 0 {
		return nil
	}
	t, skip := e.thread(ctx, si, reports)
	if skip != "" {
		e.Log.Info("comments not answered: "+skip, "shift", si.ID, "work_item", si.WorkItemID, "round", round, "answers", len(answers))
		return nil
	}
	answerer, can := t.forge.(provider.CommentAnswerer)
	if !can {
		return nil
	}
	notes, err := e.Store.ShiftReviews(ctx, si.ID, round)
	if err != nil {
		e.Log.Error("comments not answered: reviews read failed", "shift", si.ID, "round", round, "err", err)
		return nil
	}
	release, err := e.awaitCommentLease(ctx, t, answersSlotKey)
	if err != nil {
		e.Log.Warn("comments answered without their lease: "+err.Error(), "shift", si.ID, "repo", t.repo, "pr", t.pr)
	} else {
		defer release()
	}
	published, err := t.forge.Comments(ctx, t.repo, t.pr)
	if err != nil {
		e.Log.Warn("comments answered without a look for earlier answers: comments list failed",
			"shift", si.ID, "repo", t.repo, "pr", t.pr, "err", err)
	}

	answered := answeredComments{}
	var fresh []provider.CommentAnswer
	for _, n := range notes {
		if !n.Comment || n.CommentID == "" || n.PR != t.pr || n.Repo != t.repo {
			continue
		}
		marker := answerMarker(si.ID, n.CommentID)
		earlier := slices.IndexFunc(published, func(c provider.Comment) bool {
			return strings.HasPrefix(strings.TrimSpace(c.Body), marker)
		})
		answered[n.CommentID] = earlier >= 0
		a, has := answers[n.CommentID]
		if !has {
			continue
		}
		delete(answers, n.CommentID)
		body := answerBody(marker, a.run, a.text, e.startsOnComment(si, t))
		if earlier < 0 {
			fresh = append(fresh, provider.CommentAnswer{CommentID: n.CommentID, Body: body})
			continue
		}
		if strings.TrimSpace(published[earlier].Body) != body {
			if err := t.forge.EditComment(ctx, t.repo, t.pr, published[earlier].ID, body); err != nil {
				e.Log.Error("answer under a comment not updated", "shift", si.ID, "repo", t.repo, "pr", t.pr, "comment", n.CommentID, "err", err)
			}
		}
	}
	if len(fresh) > 0 {
		posted, err := answerer.AnswerComments(ctx, t.repo, t.pr, fresh)
		if err != nil {
			e.Log.Error("comments not answered", "shift", si.ID, "repo", t.repo, "pr", t.pr, "err", err)
		}
		for _, id := range posted {
			answered[id] = true
		}
	}
	e.Log.Info("comments answered", "shift", si.ID, "round", round, "repo", t.repo, "pr", t.pr,
		"new", len(fresh), "not_briefed", len(answers))
	return answered
}

func answerMarker(shiftID int64, commentID string) string {
	return fmt.Sprintf("<!-- ploeg:answer shift=%d comment=%s -->", shiftID, commentID)
}

func answerBody(marker string, r store.RunReport, text string, startsOnComment bool) string {
	by := "Posted by Ploeg for the " + r.Role + "."
	if d := r.Delivery; d != nil && d.Head != "" && d.Head != d.HeadBefore {
		by = "Posted by Ploeg for the " + r.Role + ", with commit " + short(d.Head) + "."
	}
	if startsOnComment {
		by += " Not settled? Reply in a review, or start your reply with `/ploeg`."
	}
	return marker + "\n\n" + untrusted.MarkdownQuote(clipped(strings.TrimSpace(text), harness.MaxCommentAnswerLen)) + "\n\n<sub>" + by + "</sub>"
}

// allAnswered reports whether everything person asked for in notes got an
// answer of its own, so that nothing is left to tell them. A request with words
// of its own stands in no comment, and so has none.
func (answered answeredComments) allAnswered(notes []store.ReviewNote, person string) bool {
	comments := 0
	for _, n := range notes {
		switch {
		case n.Reviewer != person:
		case !n.Comment && strings.TrimSpace(n.Body) != "":
			return false
		case n.Comment && !answered[n.CommentID]:
			return false
		case n.Comment:
			comments++
		}
	}
	return comments > 0
}
