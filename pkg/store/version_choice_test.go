package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gate"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func deliverVersion(t *testing.T, id int64) (branch string) {
	t.Helper()
	ctx := context.Background()
	item, err := testStore.WorkItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	forceItemState(t, id, "queued", 0)
	branch = work.Branch(item)
	shift, err := testStore.OpenShift(ctx, id, item.Team, branch, 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.pool.Exec(ctx, `UPDATE shifts SET closed_at = now(), close_reason = 'approved' WHERE id = $1`, shift); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.pool.Exec(ctx, `INSERT INTO pull_requests (forge, repo_owner, repo_name, number, work_item_id, state)
		VALUES ('forgejo', 'acme', 'app', $1::bigint::int, $1::bigint, 'open')`, id); err != nil {
		t.Fatal(err)
	}
	forceItemState(t, id, "awaiting_review", 0)
	return branch
}

func choose(t *testing.T, id int64, command string) VersionChoice {
	t.Helper()
	got, err := testStore.ChooseVersion(context.Background(), ChooseVersion{WorkItemID: id, CommandID: command, By: "alice", AuditActor: "operator:workbench:alice"})
	if err != nil {
		t.Fatalf("choose %d: %v", id, err)
	}
	return got
}

func stopSuperseded(t *testing.T) []SupersededVersion {
	t.Helper()
	stopped := superseded(t)
	for _, v := range stopped {
		if wd, err := testStore.WithdrawWorkItem(context.Background(), v.WorkItemID, nil, "ploegd:versions", v.Reason); err != nil || !wd.Withdrawn {
			t.Fatalf("withdraw %d: %+v %v", v.WorkItemID, wd, err)
		}
	}
	return stopped
}

func threeDelivered(t *testing.T, externalID string) (first, claude, opencode int64) {
	t.Helper()
	resetTables(t)
	first = ingestVersioned(t, versionedItem(externalID, "acp/claude-code", "acp/opencode"))
	versions := versionsOf(t, first)
	claude, opencode = versions["acp/claude-code"], versions["acp/opencode"]
	for _, id := range []int64{first, claude, opencode} {
		deliverVersion(t, id)
	}
	return first, claude, opencode
}

func TestTheChosenVersionTakesTheTaskOver(t *testing.T) {
	ctx := context.Background()
	first, claude, opencode := threeDelivered(t, "61")
	if _, err := testStore.RecordEpics(ctx, "vikunja", "61", []EpicRef{{ExternalID: "9", Title: "Filters"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.RecordGateMove(ctx, GateMove{Provider: "vikunja", ExternalID: "61", Gate: gate.Development, Status: "Doing"}); err != nil {
		t.Fatal(err)
	}

	if got := choose(t, opencode, "c-1"); got.InsteadOf != first || got.Stopped || got.Already || got.State != work.StateAwaitingReview {
		t.Fatalf("choice = %+v", got)
	}
	want := []SupersededVersion{
		{WorkItemID: first, ByID: opencode, Reason: CloseReasonAnotherVersionChosen},
		{WorkItemID: claude, ByID: opencode, Reason: CloseReasonAnotherVersionChosen},
	}
	if got := stopSuperseded(t); !slices.Equal(got, want) {
		t.Fatalf("superseded = %+v, want %+v", got, want)
	}

	id, _, err := testStore.TrackerWorkItemID(ctx, "vikunja", "61")
	if err != nil || id != opencode {
		t.Fatalf("task 61 is work item %d (%v), want the chosen %d", id, err, opencode)
	}
	chosen, err := testStore.WorkItem(ctx, opencode)
	if err != nil || chosen.VersionOf != "" || chosen.Harness != "acp/opencode" {
		t.Fatalf("chosen = %+v (%v)", chosen, err)
	}
	for _, id := range []int64{first, claude} {
		if item, err := testStore.WorkItem(ctx, id); err != nil || item.VersionOf != itoa(opencode) || item.Provider != work.ProviderPloeg || item.State != work.StateWithdrawn {
			t.Errorf("work item %d = %+v (%v), want a stopped version of %d", id, item, err, opencode)
		}
	}
	var epics, gates int
	if err := testStore.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM work_item_epics WHERE work_item_id = $1), (SELECT count(*) FROM gate_transitions WHERE work_item_id = $1)`,
		opencode).Scan(&epics, &gates); err != nil || epics != 1 || gates != 1 {
		t.Errorf("the chosen version has %d epics and %d gate moves (%v), want those of the task", epics, gates, err)
	}

	detail, err := testStore.OperatorItem(ctx, first, []string{"bronze"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range detail.Versions {
		if chosen := v.WorkItemID == itoa(opencode); (v.ChosenAt != nil) != chosen || (v.ChosenBy != nil && *v.ChosenBy == "alice") != chosen {
			t.Errorf("version %+v, want only %d chosen by alice", v, opencode)
		}
	}
	if len(detail.Versions) != 3 {
		t.Errorf("versions = %+v, want all three", detail.Versions)
	}
}

func TestATaskGivenAgainGoesOnWithTheChosenVersion(t *testing.T) {
	ctx := context.Background()
	first, claude, opencode := threeDelivered(t, "62")
	branch := work.Branch(work.WorkItem{Provider: work.ProviderPloeg, ExternalID: versionExternalID(first, "acp/opencode")})
	choose(t, opencode, "c-1")
	stopSuperseded(t)

	again := versionedItem("62", "acp/claude-code", "acp/opencode")
	again.Title, again.Harness = "Add two filters", "acp/claude-code"
	if id := ingestVersioned(t, again); id != opencode {
		t.Fatalf("the task given again is work item %d, want the chosen %d", id, opencode)
	}
	item, err := testStore.WorkItem(ctx, opencode)
	if err != nil || item.State != work.StateQueued || item.Harness != "acp/opencode" || item.Title != "Add two filters" {
		t.Fatalf("chosen = %+v (%v), want it queued with its own agent", item, err)
	}
	if got, err := testStore.WorkBranch(ctx, opencode, item); err != nil || got != branch {
		t.Errorf("it goes on on %q (%v), want its own branch %q", got, err, branch)
	}
	for _, id := range []int64{first, claude} {
		if state, _ := itemStateAttempts(t, id); state != "withdrawn" {
			t.Errorf("version %d is %s, want it to stay stopped", id, state)
		}
	}
	var versions int
	if err := testStore.pool.QueryRow(ctx, `SELECT count(*) FROM work_items WHERE version_of = $1`, opencode).Scan(&versions); err != nil || versions != 2 {
		t.Errorf("%d other versions (%v), want no new ones", versions, err)
	}
	if got := superseded(t); len(got) != 0 {
		t.Errorf("superseded = %+v", got)
	}
}

func TestATaskGivenAgainAfterTheMergeStartsAnew(t *testing.T) {
	ctx := context.Background()
	_, _, opencode := threeDelivered(t, "63")
	choose(t, opencode, "c-1")
	stopSuperseded(t)
	settleDone(t, opencode)
	if _, err := testStore.pool.Exec(ctx, `UPDATE pull_requests SET state = 'merged' WHERE work_item_id = $1`, opencode); err != nil {
		t.Fatal(err)
	}

	if id := ingestVersioned(t, versionedItem("63", "acp/claude-code")); id != opencode {
		t.Fatalf("work item %d, want %d", id, opencode)
	}
	item, err := testStore.WorkItem(ctx, opencode)
	if err != nil || item.State != work.StateQueued || item.Harness != "" {
		t.Fatalf("work item = %+v (%v), want the agents of the board again", item, err)
	}
	var queued int
	if err := testStore.pool.QueryRow(ctx, `SELECT count(*) FROM work_items WHERE version_of = $1 AND state = 'queued'`, opencode).Scan(&queued); err != nil || queued != 1 {
		t.Errorf("%d versions queued (%v), want the one the board asks for", queued, err)
	}
	if got := superseded(t); len(got) != 0 {
		t.Errorf("a version of the new start is stopped by the earlier choice: %+v", got)
	}
}

func TestAPersonChangesTheirMind(t *testing.T) {
	ctx := context.Background()
	first, claude, opencode := threeDelivered(t, "64")
	forceItemState(t, claude, "active", 1)
	choose(t, opencode, "c-1")
	stopSuperseded(t)

	back := choose(t, first, "c-2")
	if !back.Stopped || back.State != work.StateAwaitingReview || back.InsteadOf != opencode {
		t.Fatalf("choice = %+v, want the first version back in review", back)
	}
	if got, want := stopSuperseded(t), []SupersededVersion{{WorkItemID: opencode, ByID: first, Reason: CloseReasonAnotherVersionChosen}}; !slices.Equal(got, want) {
		t.Fatalf("superseded = %+v, want %+v", got, want)
	}
	if id, _, err := testStore.TrackerWorkItemID(ctx, "vikunja", "64"); err != nil || id != first {
		t.Fatalf("task 64 is work item %d (%v), want %d", id, err, first)
	}
	if halfway := choose(t, claude, "c-3"); !halfway.Stopped || halfway.State != work.StateNeedsHuman {
		t.Fatalf("choice = %+v, want a version stopped halfway to wait for a person", halfway)
	}
	if got := stopSuperseded(t); len(got) != 1 || got[0].WorkItemID != first {
		t.Fatalf("superseded = %+v, want only %d", got, first)
	}
	if again := choose(t, claude, "c-4"); !again.Already {
		t.Errorf("choice = %+v, want the version that is chosen already", again)
	}
	var chosen int
	if err := testStore.pool.QueryRow(ctx, `SELECT count(*) FROM work_items WHERE chosen_at IS NOT NULL`).Scan(&chosen); err != nil || chosen != 1 {
		t.Errorf("%d chosen versions (%v), want one", chosen, err)
	}
}

func TestAChoiceIsMadeOnce(t *testing.T) {
	ctx := context.Background()
	first, claude, opencode := threeDelivered(t, "65")
	choose(t, opencode, "c-1")
	if again := choose(t, opencode, "c-1"); !again.Replayed || again.InsteadOf != first {
		t.Errorf("replay = %+v", again)
	}
	if _, err := testStore.ChooseVersion(ctx, ChooseVersion{WorkItemID: claude, CommandID: "c-1", By: "alice"}); !errors.Is(err, ErrChoiceConflict) {
		t.Errorf("the same command for another version: %v", err)
	}
	var recorded int
	if err := testStore.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = $1`, ActionVersionChosen).Scan(&recorded); err != nil || recorded != 1 {
		t.Errorf("%d choices recorded (%v), want one", recorded, err)
	}
}

func TestWhatCannotBeChosen(t *testing.T) {
	ctx := context.Background()
	refused := func(name string, id int64, teams []string, want error) {
		t.Helper()
		c := ChooseVersion{WorkItemID: id, Teams: teams, CommandID: "c-1", By: "alice"}
		if _, err := testStore.VersionToChoose(ctx, c); !errors.Is(err, want) {
			t.Errorf("%s: asked: %v, want %v", name, err, want)
		}
		if _, err := testStore.ChooseVersion(ctx, c); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	first, claude, opencode := threeDelivered(t, "66")
	refused("another team's version", opencode, []string{"silver"}, ErrWorkItemNotFound)
	alone := ingestVersioned(t, versionedItem("67"))
	deliverVersion(t, alone)
	refused("work without versions", alone, nil, ErrNothingToChoose)
	if _, err := testStore.pool.Exec(ctx, `DELETE FROM pull_requests WHERE work_item_id = $1`, claude); err != nil {
		t.Fatal(err)
	}
	refused("a version without a pull request", claude, nil, ErrVersionWithoutPullRequest)
	settleDone(t, first)
	if _, err := testStore.pool.Exec(ctx, `UPDATE pull_requests SET state = 'merged' WHERE work_item_id = $1`, first); err != nil {
		t.Fatal(err)
	}
	refused("a merged version", first, nil, ErrVersionMerged)
	refused("a version beside a merged one", opencode, nil, ErrVersionMerged)

	_, _, opencode = threeDelivered(t, "68")
	if _, err := testStore.WithdrawWorkItem(ctx, opencode, nil, "webhook:vikunja", CloseReasonAnotherVersionMerged); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.pool.Exec(ctx, `UPDATE audit_log SET detail = detail || '{"reason": "withdrawn_unassigned"}' WHERE work_item_id = $1 AND action = 'work_item.withdrawn'`, opencode); err != nil {
		t.Fatal(err)
	}
	refused("a version of a task that was taken back", opencode, nil, ErrVersionTakenBack)
}

func TestAVersionStartedAfterTheChoiceIsKept(t *testing.T) {
	ctx := context.Background()
	first, _, opencode := threeDelivered(t, "69")
	choose(t, opencode, "c-1")
	stopSuperseded(t)
	target := work.Target{Forge: "forgejo", Owner: "acme", Repo: "app", BaseBranch: "main"}
	later, err := testStore.AdmitOperatorWorkItem(ctx, "workbench", "alice", admitVersion("a-9", itoa(first), "acp/goose"), target, 5)
	if err != nil {
		t.Fatal(err)
	}
	if got := superseded(t); len(got) != 0 {
		t.Fatalf("superseded = %+v, want the later version to be built", got)
	}
	for id, want := range map[int64]bool{opencode: false, later.WorkItemID: true} {
		if got, err := testStore.AwaitsChoice(ctx, id); err != nil || got != want {
			t.Errorf("work item %d awaits a choice: %v (%v), want %v", id, got, err, want)
		}
	}
}

func TestWhichPullRequestsAwaitAChoice(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	awaits := func(name string, id int64, want bool) {
		t.Helper()
		if got, err := testStore.AwaitsChoice(ctx, id); err != nil || got != want {
			t.Errorf("%s: %v (%v), want %v", name, got, err, want)
		}
		if got, err := testStore.HasVersions(ctx, id); name != "alone" && (err != nil || !got) {
			t.Errorf("%s: has versions %v (%v)", name, got, err)
		}
	}
	awaits("alone", ingestVersioned(t, versionedItem("70")), false)
	first := ingestVersioned(t, versionedItem("71", "acp/opencode"))
	version := versionsOf(t, first)["acp/opencode"]
	awaits("the first of two", first, true)
	awaits("the second of two", version, true)
	if _, err := testStore.pool.Exec(ctx, `UPDATE work_items SET trial = 't-1' WHERE id = $1`, version); err != nil {
		t.Fatal(err)
	}
	awaits("the usual agent beside one on trial", first, false)
	awaits("the agent on trial", version, true)
	if _, err := testStore.pool.Exec(ctx, `UPDATE work_items SET trial = NULL WHERE id = $1`, version); err != nil {
		t.Fatal(err)
	}
	forceItemState(t, version, "withdrawn", 0)
	awaits("the one left when the other stopped", first, false)
}

func TestAnUnversionedItemKeepsTheBranchItsItemNames(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	id := ingestVersioned(t, versionedItem("72"))
	if _, err := testStore.OpenShift(ctx, id, "bronze", "agent/an-older-name", 5); err != nil {
		t.Fatal(err)
	}
	item, err := testStore.WorkItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := testStore.WorkBranch(ctx, id, item); err != nil || got != work.Branch(item) {
		t.Errorf("branch = %q (%v), want %q", got, err, work.Branch(item))
	}
}

func TestAChosenVersionOfATrialKeepsTheFilesOfItsTask(t *testing.T) {
	ctx := context.Background()
	first, _, tried := threeDelivered(t, "73")
	if _, err := testStore.pool.Exec(ctx, `UPDATE work_items SET trial = 't-1' WHERE id = $1`, tried); err != nil {
		t.Fatal(err)
	}
	notes, _, err := testStore.AddWorkItemContext(ctx, contextUpload(first, "# notes\n"))
	if err != nil {
		t.Fatal(err)
	}
	given := func(when string) {
		t.Helper()
		forceItemState(t, tried, "queued", 0)
		shift, err := testStore.OpenShift(ctx, tried, "bronze", "agent/tried", 10)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := testStore.OpenRound(ctx, shift, 0, []Role{{Name: "builder", Writes: true, Cap: 1}}); err != nil {
			t.Fatal(err)
		}
		run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 1)
		if err != nil {
			t.Fatal(err)
		}
		if refs, err := testStore.RunContext(ctx, run.RunToken); err != nil || len(refs) != 1 || refs[0].ID != notes.ID {
			t.Errorf("%s: files = %+v (%v), want those of the task", when, refs, err)
		}
		if _, err := testStore.WithdrawWorkItem(ctx, tried, nil, "operator:workbench:alice", CloseReasonWithdrawnByOperator); err != nil {
			t.Fatal(err)
		}
	}
	given("before the choice")
	choose(t, tried, "c-1")
	stopSuperseded(t)
	given("after the choice")
}
