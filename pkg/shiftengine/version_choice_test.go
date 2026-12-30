package shiftengine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type preparingForge struct {
	*closingForge
	reopened, ready []int
	readyErr        error
}

func (f *preparingForge) ReopenPullRequest(_ context.Context, _ string, pr int) error {
	f.reopened = append(f.reopened, pr)
	return f.closeErr
}

func (f *preparingForge) MarkPullRequestReady(_ context.Context, _ string, pr int) error {
	f.ready = append(f.ready, pr)
	return f.readyErr
}

func draftVersions(t *testing.T, externalID string) (e *Engine, forge *preparingForge, tracker *fakeTracker, first, version int64) {
	t.Helper()
	resetTables(t)
	e = uniformEngine(t)
	draft := true
	forge = &preparingForge{closingForge: &closingForge{open: map[string][]int{}, fakeForge: &fakeForge{
		prStates: map[int]provider.PullRequestState{},
		prFacts:  map[int]provider.PullRequestFacts{81: {HeadSHA: reviewedHead, Draft: &draft}, 82: {HeadSHA: reviewedHead, Draft: &draft}}}}}
	e.Forges, e.DefaultForge = map[string]provider.ForgeProvider{"webgrip": forge}, "webgrip"
	tracker = &fakeTracker{}
	e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
	first, version = bothInReview(t, e, externalID)
	return e, forge, tracker, first, version
}

func chooseVersion(t *testing.T, id int64, command string) {
	t.Helper()
	if _, err := testStore.ChooseVersion(context.Background(), store.ChooseVersion{WorkItemID: id, CommandID: command, By: "dana@example.org", AuditActor: "operator:workbench:dana"}); err != nil {
		t.Fatal(err)
	}
}

func TestTheTaskAsksAPersonToChooseBetweenDrafts(t *testing.T) {
	for name, tc := range map[string]struct {
		link, want string
	}{
		"the deployment says where":   {"https://follow.example.org/#work/{workItemId}", "choose the one to go on with at https://follow.example.org/#work/"},
		"the deployment says nowhere": {"", "choose the one to go on with in the application you follow this work in."},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, tracker, _, _ := draftVersions(t, "710")
			e.ReportLinks.WorkItem = tc.link
			resetTables(t)
			tracker.comments = nil
			bothInReview(t, e, "710")
			if len(tracker.comments) == 0 {
				t.Fatal("the task heard nothing")
			}
			last := tracker.comments[len(tracker.comments)-1]
			for _, want := range []string{"/pulls/82", "It is a draft until a person chooses it.", tc.want} {
				if !strings.Contains(last, want) {
					t.Errorf("the comment misses %q: %s", want, last)
				}
			}
			for _, unwanted := range []string{"Merge the version you want", "Please review and merge"} {
				if strings.Contains(last, unwanted) {
					t.Errorf("a draft that waits for a choice is not merged, but the comment says %q: %s", unwanted, last)
				}
			}
		})
	}
}

func TestAStoppedVersionIsReopenedAndAMergedOneIsNot(t *testing.T) {
	ctx := context.Background()
	e, forge, _, _, version := draftVersions(t, "711")
	if err := e.ReopenVersion(ctx, version); err != nil || len(forge.reopened) != 0 {
		t.Fatalf("an open pull request was reopened %v (%v)", forge.reopened, err)
	}
	forge.prStates[82] = provider.PullRequestClosed
	if err := e.ReopenVersion(ctx, version); err != nil || !slices.Equal(forge.reopened, []int{82}) {
		t.Fatalf("reopened %v (%v), want pull request 82", forge.reopened, err)
	}
	forge.closeErr = errors.New("the source branch is gone")
	if err := e.ReopenVersion(ctx, version); err == nil {
		t.Error("the forge refused to reopen it, and nobody hears")
	}
	forge.prStates[82] = provider.PullRequestMerged
	if err := e.ReopenVersion(ctx, version); !errors.Is(err, store.ErrVersionMerged) {
		t.Errorf("a merged pull request = %v, want ErrVersionMerged", err)
	}
	delete(e.Forges, "webgrip")
	if err := e.ReopenVersion(ctx, version); err == nil {
		t.Error("a forge Ploeg does not know counts as an open pull request")
	}
}

func TestTheChosenVersionIsHandedOverAsAReadyPullRequest(t *testing.T) {
	ctx := context.Background()
	e, forge, tracker, _, version := draftVersions(t, "712")
	chooseVersion(t, version, "c-1")
	tracker.comments, tracker.statuses = nil, nil
	ready := false
	forge.prFacts[82] = provider.PullRequestFacts{HeadSHA: reviewedHead, Draft: &ready}

	pr := e.HandVersionOver(ctx, version)
	if !pr.Ready || pr.Number != 82 || pr.Repository != "webgrip/ploeg" || pr.URL != pullRequestLink("82") || pr.Error != "" {
		t.Fatalf("handed over %+v", pr)
	}
	if !slices.Equal(forge.ready, []int{82}) {
		t.Errorf("marked %v ready, want [82]", forge.ready)
	}
	if recorded := operatorPullRequest(t, version); recorded.Draft == nil || *recorded.Draft {
		t.Errorf("Ploeg still calls the pull request a draft: %+v", recorded)
	}

	e.TellTaskOfChoice(ctx, version, "dana@example.org", pr)
	if want := []work.State{work.StateAwaitingReview}; !slices.Equal(tracker.statuses, want) {
		t.Errorf("the task moved to %v, want %v", tracker.statuses, want)
	}
	comment := lastTrackerComment(t, tracker)
	for _, want := range []string{"goes on with the version by `" + versionHarness + "`.", "chosen by ", pullRequestLink("82"), "keeps their branches", "Please review and merge"} {
		if !strings.Contains(comment, want) {
			t.Errorf("the comment misses %q: %s", want, comment)
		}
	}
	if strings.Contains(comment, "draft") {
		t.Errorf("a ready pull request is called a draft: %s", comment)
	}
}

func TestADraftMarkPloegCannotTakeOffIsSaid(t *testing.T) {
	ctx := context.Background()
	e, forge, tracker, _, version := draftVersions(t, "713")
	chooseVersion(t, version, "c-1")
	forge.readyErr = errors.New("403 insufficient scope")

	pr := e.HandVersionOver(ctx, version)
	if pr.Ready || !strings.Contains(pr.Error, "insufficient scope") || pr.Number != 82 {
		t.Fatalf("handed over %+v, want what the forge refused", pr)
	}
	e.TellTaskOfChoice(ctx, version, "dana", pr)
	if comment := lastTrackerComment(t, tracker); !strings.Contains(comment, "Mark it as ready on the forge.") {
		t.Errorf("the comment does not ask a person to mark it as ready: %s", comment)
	}
}

func TestTheTaskHearsWhatAChosenVersionStillNeeds(t *testing.T) {
	for state, want := range map[work.State]string{
		work.StateAwaitingReview: "Please review and merge",
		work.StateNeedsHuman:     "Ploeg stopped on it before it was ready.",
		work.StateActive:         "An agent still works on it.",
		work.StateQueued:         "An agent still works on it.",
	} {
		got := choiceMessage(work.WorkItem{State: state, Harness: versionHarness}, "", store.ChosenPullRequest{URL: pullRequestLink("82"), Ready: true})
		if !strings.Contains(got, want) || !strings.Contains(got, "It was chosen by a person.") {
			t.Errorf("%s: %s", state, got)
		}
	}
}

func TestTheOtherVersionsAreClosedForTheChosenOne(t *testing.T) {
	ctx := context.Background()
	e, forge, _, first, version := draftVersions(t, "714")
	chooseVersion(t, version, "c-1")
	stopped, err := testStore.SupersededVersions(ctx)
	if err != nil || len(stopped) != 1 || stopped[0].WorkItemID != first {
		t.Fatalf("superseded = %v (%v), want the first version", stopped, err)
	}
	got := e.CloseSupersededPullRequest(ctx, stopped[0])
	if !got.Closed || !got.Chosen || got.PullRequest != 81 || got.ByID != version {
		t.Fatalf("closure = %+v, want pull request 81 closed for the chosen version", got)
	}
	comment := forge.comments[len(forge.comments)-1].Body
	for _, want := range []string{"a person goes on with another version of the same task: " + pullRequestLink("82"), "Its branch is kept", "Choose this version instead"} {
		if !strings.Contains(comment, want) {
			t.Errorf("the comment misses %q: %s", want, comment)
		}
	}
}

func TestTheChosenVersionGoesOnWhereItWas(t *testing.T) {
	ctx := context.Background()
	e, forge, _, _, version := draftVersions(t, "715")
	before, err := testStore.WorkItem(ctx, version)
	if err != nil {
		t.Fatal(err)
	}
	branch := work.Branch(before)
	chooseVersion(t, version, "c-1")
	if action, err := testStore.RecordChangesRequested(ctx, store.ChangesRequested{WorkItemID: version, Provider: "webgrip", Repo: "webgrip/ploeg", PR: 82,
		Reviewer: "dana", Body: "Make this 9.50.", ReviewID: "1"}); err != nil || action != store.ReviewRequeued {
		t.Fatalf("the review = %q (%v), want the chosen version sent back", action, err)
	}
	e.EvaluateAll(ctx)
	shifts, err := testStore.LiveShifts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, shift := range shifts {
		if shift.WorkItemID == version && shift.Branch == branch {
			return
		}
	}
	t.Errorf("live Shifts = %+v, want the chosen version on %s; reads %v", shifts, branch, forge.reads)
}
