package shiftengine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestARebaseThatLeavesNothingToMergeIsToldOnTheTaskItCameFrom(t *testing.T) {
	ctx := context.Background()
	oneFile := provider.ChangedPaths{Paths: []provider.ChangedPath{{Path: "a.go", Status: provider.PathModified}}}
	for name, tc := range map[string]struct {
		paths provider.ChangedPaths
		err   error
		empty bool
	}{
		"the base branch has the same change": {empty: true},
		"a change is left":                    {paths: oneFile},
		"the forge does not tell it":          {err: errors.New("forge down")},
	} {
		t.Run(name, func(t *testing.T) {
			resetTables(t)
			forge, tracker := &pathsForge{fakeForge: &fakeForge{}}, &fakeTracker{}
			forge.paths = oneFile
			e := newEngine(reviewPlan())
			e.Forges = map[string]provider.ForgeProvider{"webgrip": forge}
			e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
			item := work.WorkItem{Provider: "vikunja", ExternalID: "9302", Team: "bronze", Title: "t",
				Target: &work.Target{Forge: "webgrip", Owner: "o", Repo: "r", BaseBranch: "main"}}
			id, _, err := testStore.IngestAssigned(ctx, item)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.EnsureShift(ctx, id, item); err != nil {
				t.Fatal(err)
			}
			runRound(t, e, id, "builder", work.OutcomePROpened, "")
			runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)
			told := len(tracker.comments)

			followUp := queueRebase(t, id, shiftBranch(t, id))
			rebase, err := testStore.WorkItem(ctx, followUp)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.EnsureShift(ctx, followUp, rebase); err != nil {
				t.Fatal(err)
			}
			forge.paths, forge.err = tc.paths, tc.err
			runRound(t, e, followUp, "builder", work.OutcomePRUpdated, "")
			runRound(t, e, followUp, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)

			said := strings.Join(tracker.comments[told:], "\n")
			if got := strings.Contains(said, "Nothing is left to merge") && strings.Contains(said, "`main`"); got != tc.empty {
				t.Errorf("says that nothing is left = %t, want %t: %q", got, tc.empty, said)
			}
			if !tc.empty && said != "" {
				t.Errorf("the task hears %q about a rebase that went well, want nothing", said)
			}
		})
	}
}
