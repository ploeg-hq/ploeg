package shiftengine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const versionHarness = "acp/claude-code"

func twoVersions(t *testing.T, externalID string) (first, version int64) {
	t.Helper()
	first, _, err := testStore.IngestAssigned(context.Background(), work.WorkItem{
		Provider: "vikunja", ExternalID: externalID, Team: "silver", Title: "t", Origin: work.OriginAssignment,
		Versions: []string{versionHarness},
		Target:   &work.Target{Forge: "webgrip", Owner: "webgrip", Repo: "ploeg", BaseBranch: "development"},
	})
	if err != nil {
		t.Fatal(err)
	}
	others, err := testStore.UnfinishedVersions(context.Background(), first)
	if err != nil || len(others) != 1 {
		t.Fatalf("versions = %v (%v), want one", others, err)
	}
	return first, others[0]
}

func reportNextRun(t *testing.T, e *Engine, outcome work.Outcome, links ...string) {
	t.Helper()
	ctx := context.Background()
	run, err := testStore.ClaimRole(ctx, "silver", "", time.Minute, 0)
	if err != nil || run == nil {
		t.Fatalf("claim: %v", err)
	}
	stuck := ""
	if outcome == work.OutcomeStuck {
		stuck = "the tests do not run here"
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(outcome, "done", stuck, links, nil, nil)); err != nil {
		t.Fatal(err)
	}
	e.EvaluateAll(ctx)
}

func pullRequestLink(number string) string {
	return "https://forgejo.webgrip.dev/webgrip/ploeg/pulls/" + number
}

func bothInReview(t *testing.T, e *Engine, externalID string) (first, version int64) {
	t.Helper()
	first, version = twoVersions(t, externalID)
	e.EvaluateAll(context.Background())
	reportNextRun(t, e, work.OutcomePROpened, pullRequestLink("81"))
	e.EvaluateAll(context.Background())
	reportNextRun(t, e, work.OutcomePROpened, pullRequestLink("82"))
	for _, id := range []int64{first, version} {
		if got := itemState(t, id); got != "awaiting_review" {
			t.Fatalf("setup: work item %d is %s, want awaiting_review", id, got)
		}
	}
	return first, version
}

func TestAVersionStartsOnlyAfterTheFirstPassedItsChecks(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e := uniformEngine(t)
	first, version := twoVersions(t, "700")
	item, err := testStore.WorkItem(ctx, version)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureShift(ctx, version, item); err != nil {
		t.Fatal(err)
	}
	live := func() []int64 {
		t.Helper()
		shifts, err := testStore.LiveShifts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, s := range shifts {
			ids = append(ids, s.WorkItemID)
		}
		return ids
	}
	if got := live(); len(got) != 0 {
		t.Fatalf("work items %v have a Shift before the first version has one", got)
	}
	e.EvaluateAll(ctx)
	e.EvaluateAll(ctx)
	if got := live(); len(got) != 2 {
		t.Fatalf("work items %v have a Shift, want %d and %d", got, first, version)
	}
}

func TestTheTaskHearsOfEveryVersionByItsAgent(t *testing.T) {
	resetTables(t)
	e := uniformEngine(t)
	tracker := &fakeTracker{}
	e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
	bothInReview(t, e, "701")

	if len(tracker.comments) != 2 {
		t.Fatalf("tracker comments = %q, want one for each version", tracker.comments)
	}
	for i, want := range [][]string{
		{"This is the version by the Team's own agent.", "/pulls/81", "Merge the version you want."},
		{"This is the version by `" + versionHarness + "`.", "/pulls/82", "Merge the version you want."},
	} {
		for _, part := range want {
			if !strings.Contains(tracker.comments[i], part) {
				t.Errorf("comment %d misses %q: %s", i, part, tracker.comments[i])
			}
		}
	}
}

func TestTheTaskOfAVersionThatStoppedWaitsForWhatItsOtherVersionsWaitFor(t *testing.T) {
	for name, tc := range map[string]struct {
		first    work.Outcome
		statuses []work.State
	}{
		"another one waits for a review": {work.OutcomePROpened, []work.State{work.StateActive, work.StateActive, work.StateAwaitingReview, work.StateAwaitingReview}},
		"every one stopped":              {work.OutcomeStuck, []work.State{work.StateActive, work.StateActive, work.StateNeedsHuman}},
	} {
		t.Run(name, func(t *testing.T) {
			resetTables(t)
			e := uniformEngine(t)
			tracker := &fakeTracker{}
			e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
			twoVersions(t, "702")
			e.EvaluateAll(context.Background())
			reportNextRun(t, e, tc.first, pullRequestLink("81"))
			e.EvaluateAll(context.Background())
			reportNextRun(t, e, work.OutcomeStuck)

			if len(tracker.comments) != 2 || !strings.Contains(tracker.comments[1], versionHarness) {
				t.Errorf("tracker comments = %q, want the stopped version named", tracker.comments)
			}
			if !slices.Equal(tracker.statuses, tc.statuses) {
				t.Errorf("the task was moved to %v, want %v", tracker.statuses, tc.statuses)
			}
		})
	}
}

func TestATaskIsWorkedOnAgainWhileAPersonsReviewOfOneVersionIsHandled(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e := uniformEngine(t)
	tracker := &fakeTracker{}
	e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
	_, version := bothInReview(t, e, "703")
	tracker.statuses = nil
	action, err := testStore.RecordChangesRequested(ctx, store.ChangesRequested{WorkItemID: version, Provider: "webgrip", Repo: "webgrip/ploeg", PR: 82,
		Reviewer: "dana", Body: "Make this 9.50.", ReviewID: "1"})
	if err != nil || action != store.ReviewRequeued {
		t.Fatalf("the review = %q (%v), want the version sent back", action, err)
	}

	e.EvaluateAll(ctx)
	if want := []work.State{work.StateActive}; !slices.Equal(tracker.statuses, want) {
		t.Fatalf("the task was moved to %v when the version was sent back, want %v", tracker.statuses, want)
	}
	reportNextRun(t, e, work.OutcomePRUpdated, pullRequestLink("82"))

	if want := []work.State{work.StateActive, work.StateAwaitingReview}; !slices.Equal(tracker.statuses, want) {
		t.Errorf("the task was moved to %v, want %v", tracker.statuses, want)
	}
}

func TestATaskWithOneVersionReadsAsBefore(t *testing.T) {
	resetTables(t)
	e := uniformEngine(t)
	tracker := &fakeTracker{}
	e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
	openUniform(t, e, "703")
	reportNextRun(t, e, work.OutcomePROpened, pullRequestLink("81"))
	if got := lastTrackerComment(t, tracker); strings.Contains(got, "version") {
		t.Errorf("a task with one version speaks of versions: %s", got)
	}
}

type settledFirst struct {
	tracker *fakeTracker
	calls   int
	told    int
}

func (s *settledFirst) SettleVersions(context.Context) {
	s.calls++
	s.told = len(s.tracker.statuses)
}

func TestAMergedVersionMarksItsTaskDoneAfterTheOthersStopped(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e := uniformEngine(t)
	_, version := bothInReview(t, e, "704")
	tracker := &fakeTracker{}
	w := newReviewWatch(&fakeForge{}, tracker)
	settler := &settledFirst{tracker: tracker}
	w.Versions = settler

	if err := w.HandleForgeEvent(ctx, "forgejo", provider.ForgeEvent{Kind: provider.ForgePRMerged, Repo: "webgrip/ploeg", PR: 82}); err != nil {
		t.Fatal(err)
	}
	if got := itemState(t, version); got != "done" {
		t.Fatalf("the merged version is %s", got)
	}
	if len(tracker.statuses) != 1 || tracker.statuses[0] != work.StateDone || !strings.Contains(lastTrackerComment(t, tracker), "/pulls/82") {
		t.Errorf("the task heard statuses %v and %q", tracker.statuses, tracker.comments)
	}
	if settler.calls != 1 || settler.told != 0 {
		t.Errorf("the other versions were settled %d times, after %d status writes; want once, before the task closes", settler.calls, settler.told)
	}
}

func TestAClosedVersionTellsTheTaskNothing(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e := uniformEngine(t)
	_, version := bothInReview(t, e, "705")
	tracker := &fakeTracker{}
	if err := newReviewWatch(&fakeForge{}, tracker).HandleForgeEvent(ctx, "forgejo",
		provider.ForgeEvent{Kind: provider.ForgePRClosed, Repo: "webgrip/ploeg", PR: 82}); err != nil {
		t.Fatal(err)
	}
	if got := itemState(t, version); got != "needs_human" {
		t.Fatalf("the closed version is %s", got)
	}
	if len(tracker.comments) != 0 || len(tracker.statuses) != 0 {
		t.Errorf("the task heard %q and %v about a version a person closed", tracker.comments, tracker.statuses)
	}
}

func TestASupersededPullRequestIsClosedAndNamesTheMergedOne(t *testing.T) {
	resetTables(t)
	e := uniformEngine(t)
	first, version := bothInReview(t, e, "706")
	forge := &closingForge{fakeForge: &fakeForge{}, open: map[string][]int{}}
	e.Forges, e.DefaultForge = map[string]provider.ForgeProvider{"webgrip": forge}, "webgrip"

	got := e.CloseSupersededPullRequest(context.Background(), store.SupersededVersion{WorkItemID: first, ByID: version, Reason: store.CloseReasonAnotherVersionMerged})
	if !got.Closed || got.PullRequest != 81 || got.Repository != "webgrip/ploeg" || got.Error != "" || got.ByID != version {
		t.Fatalf("closure = %+v, want pull request 81 closed", got)
	}
	if len(forge.closed) != 1 || forge.closed[0] != 81 {
		t.Errorf("closed = %v, want [81]", forge.closed)
	}
	last := forge.comments[len(forge.comments)-1].Body
	if !strings.Contains(last, pullRequestLink("82")) || !strings.Contains(last, "Its branch is kept") {
		t.Errorf("the comment does not say why: %s", last)
	}
}

func TestATaskHearsWhichAgentWorkedOnWhichRole(t *testing.T) {
	for name, tc := range map[string]struct {
		item work.WorkItem
		want string
	}{
		"nothing chosen":         {work.WorkItem{}, "by the Team's own agent"},
		"one agent for all":      {work.WorkItem{Harness: "acp/opencode"}, "by `acp/opencode`"},
		"another on one Role":    {work.WorkItem{Harness: "acp/opencode", RoleChoices: work.RoleChoices{{Role: "reviewer", Harness: "acp/codex"}}}, "by `acp/opencode`, `acp/codex` as reviewer"},
		"the same on one Role":   {work.WorkItem{Harness: "acp/opencode", RoleChoices: work.RoleChoices{{Role: "reviewer", Harness: "acp/opencode"}}}, "by `acp/opencode`"},
		"only a model on a Role": {work.WorkItem{RoleChoices: work.RoleChoices{{Role: "builder", Model: "kimi-k3"}}}, "by the Team's own agent"},
		"an agent a person made": {work.WorkItem{RoleChoices: work.RoleChoices{{Role: "builder", Harness: "acp/opencode", Agent: work.ChosenAgent{Name: "Careful <builder>"}}, {Role: "reviewer", Harness: "acp/codex"}}}, "with Careful &lt;builder&gt; as builder, `acp/codex` as reviewer"},
	} {
		if got := versionBy(tc.item); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
