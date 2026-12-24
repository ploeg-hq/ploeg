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

func TestAPullRequestThatChangesNothingAnyMoreIsNotAPersonsToMerge(t *testing.T) {
	ctx := context.Background()
	oneFile := provider.ChangedPaths{Paths: []provider.ChangedPath{{Path: "a.go", Status: provider.PathModified}}}
	for name, tc := range map[string]struct {
		paths provider.ChangedPaths
		err   error
		empty bool
	}{
		"everything was taken back":  {empty: true},
		"a change is left":           {paths: oneFile},
		"the forge does not tell it": {err: errors.New("forge down")},
	} {
		t.Run(name, func(t *testing.T) {
			resetTables(t)
			forge, tracker := &pathsForge{fakeForge: &fakeForge{}}, &fakeTracker{}
			e := newEngine(reviewPlan())
			e.Forges = map[string]provider.ForgeProvider{"webgrip": forge}
			e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
			item := work.WorkItem{Provider: "vikunja", ExternalID: "9301", Team: "bronze", Title: "t",
				Target: &work.Target{Forge: "webgrip", Owner: "o", Repo: "r", BaseBranch: "main"}}
			for range 2 {
				id, _, err := testStore.IngestAssigned(ctx, item)
				if err != nil {
					t.Fatal(err)
				}
				if err := e.EnsureShift(ctx, id, item); err != nil {
					t.Fatal(err)
				}
				runRound(t, e, id, "builder", work.OutcomePROpened, "")
				runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)
				forge.paths, forge.err = tc.paths, tc.err
			}
			if len(tracker.comments) != 2 {
				t.Fatalf("comments = %q, want one per Shift", tracker.comments)
			}
			if first := tracker.comments[0]; !strings.Contains(first, "Please review and merge") {
				t.Errorf("a pull request that was just opened is called empty: %q", first)
			}
			second := tracker.comments[1]
			if got := strings.Contains(second, "Nothing is left to merge") && strings.Contains(second, "Close the pull request"); got != tc.empty {
				t.Errorf("says that nothing is left = %t, want %t: %q", got, tc.empty, second)
			}
			for _, ask := range []string{"Please review and merge", "a person is asked to"} {
				if got := strings.Contains(second, ask); got == tc.empty {
					t.Errorf("says %q = %t: %q", ask, got, second)
				}
			}
		})
	}
}
