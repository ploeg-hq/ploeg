package shiftengine

import (
	"context"
	"log/slog"
	"slices"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

// askForReviewAgain asks the people whose request for changes this Shift
// worked on to look again, now that the pull request waits for a person.
func (e *Engine) askForReviewAgain(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) {
	t, skip := e.thread(ctx, si, reports)
	if skip != "" {
		return
	}
	requestReviewAgain(ctx, e.Store, e.Log.With("shift", si.ID, "work_item", si.WorkItemID), si.ID, t.forge, t.repo, t.pr)
}

// requestReviewAgain asks the forge for another review by everyone whose
// request for changes the Shift worked on. The comments of the Shift's Runs do
// not say that the work is finished, and the forge keeps the old request open
// until somebody asks for a new review.
func requestReviewAgain(ctx context.Context, st *store.Store, log *slog.Logger, shiftID int64, forge provider.ForgeProvider, repo string, pr int) {
	requester, can := forge.(provider.ReviewRequester)
	if !can {
		return
	}
	notes, err := st.ShiftReviews(ctx, shiftID, 1)
	if err != nil {
		log.Error("nobody asked for another review: reviews read failed", "err", err)
		return
	}
	people := peopleWhoRequestedChanges(notes)
	if len(people) == 0 {
		return
	}
	if err := requester.RequestReview(ctx, repo, pr, people); err != nil {
		log.Error("request for another review failed", "repo", repo, "pr", pr, "reviewers", people, "err", err)
		return
	}
	log.Info("asked for another review", "repo", repo, "pr", pr, "reviewers", people)
}

func peopleWhoRequestedChanges(notes []store.ReviewNote) []string {
	var people []string
	for _, n := range notes {
		if !n.Comment && !slices.Contains(people, n.Reviewer) {
			people = append(people, n.Reviewer)
		}
	}
	return people
}
