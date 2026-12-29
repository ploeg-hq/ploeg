package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

func atoi(t *testing.T, id string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func versionedItem(externalID string, versions ...string) work.WorkItem {
	return work.WorkItem{
		Provider: "vikunja", ExternalID: externalID, Team: "bronze", Title: "Add a filter", Description: "By year.",
		Origin: work.OriginAssignment, Revision: "r1", Versions: versions,
		Target: &work.Target{Forge: "forgejo", Owner: "acme", Repo: "app", BaseBranch: "main"},
	}
}

func ingestVersioned(t *testing.T, item work.WorkItem) int64 {
	t.Helper()
	id, _, err := testStore.IngestAssigned(context.Background(), item)
	if err != nil {
		t.Fatalf("IngestAssigned: %v", err)
	}
	return id
}

func versionsOf(t *testing.T, first int64) map[string]int64 {
	t.Helper()
	rows, err := testStore.pool.Query(context.Background(), `SELECT id, harness_requested FROM work_items WHERE version_of = $1`, first)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id int64
		var harness string
		if err := rows.Scan(&id, &harness); err != nil {
			t.Fatal(err)
		}
		out[harness] = id
	}
	return out
}

func settleDone(t *testing.T, id int64) {
	t.Helper()
	forceItemState(t, id, "done", 0)
	if _, err := testStore.pool.Exec(context.Background(),
		`INSERT INTO audit_log (actor, action, work_item_id, detail) VALUES ('ploegd:review', 'work_item.done', $1, '{}')`, id); err != nil {
		t.Fatal(err)
	}
}

func mergePullRequestOf(t *testing.T, id int64) {
	t.Helper()
	if _, err := testStore.pool.Exec(context.Background(), `INSERT INTO pull_requests (forge, repo_owner, repo_name, number, work_item_id, state)
		VALUES ('forgejo', 'acme', 'app', 7, $1, 'merged')`, id); err != nil {
		t.Fatal(err)
	}
}

func superseded(t *testing.T) []SupersededVersion {
	t.Helper()
	out, err := testStore.SupersededVersions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestATrackerTaskBecomesOneWorkItemPerVersion(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	first := ingestVersioned(t, versionedItem("41", "acp/claude-code", "acp/opencode"))

	versions := versionsOf(t, first)
	if len(versions) != 2 {
		t.Fatalf("versions = %v, want one for each further Harness", versions)
	}
	item, err := testStore.WorkItem(ctx, versions["acp/claude-code"])
	if err != nil {
		t.Fatal(err)
	}
	if item.Provider != work.ProviderPloeg || item.Harness != "acp/claude-code" || item.Title != "Add a filter" ||
		item.Target == nil || item.Target.Repo != "app" || item.Team != "bronze" {
		t.Errorf("version = %+v", item)
	}
	seen := map[string]bool{}
	for _, id := range append([]int64{first}, versions["acp/claude-code"], versions["acp/opencode"]) {
		it, err := testStore.WorkItem(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if state, _ := itemStateAttempts(t, id); state != "queued" {
			t.Errorf("work item %d is %s, want queued", id, state)
		}
		seen[work.Branch(it)] = true
	}
	if len(seen) != 3 {
		t.Errorf("branches = %v, want one for each version", seen)
	}

	again := versionedItem("41", "acp/claude-code", "acp/opencode")
	again.Title = "Add two filters"
	if ingestVersioned(t, again) != first || len(versionsOf(t, first)) != 2 {
		t.Fatal("the same assignment again made new versions")
	}
	if item, _ = testStore.WorkItem(ctx, versions["acp/opencode"]); item.Title != "Add two filters" {
		t.Errorf("the version keeps the old title %q", item.Title)
	}
}

func TestGivingATaskAgainQueuesItsVersionsAgain(t *testing.T) {
	resetTables(t)
	first := ingestVersioned(t, versionedItem("42", "acp/opencode"))
	version := versionsOf(t, first)["acp/opencode"]
	for _, id := range []int64{first, version} {
		forceItemState(t, id, "needs_human", 2)
	}

	ingestVersioned(t, versionedItem("42", "acp/opencode"))
	for _, id := range []int64{first, version} {
		if state, attempts := itemStateAttempts(t, id); state != "queued" || attempts != 0 {
			t.Errorf("work item %d is %s after %d attempts, want a fresh mandate", id, state, attempts)
		}
	}
}

func TestALiveTaskKeepsAStoppedVersionStopped(t *testing.T) {
	resetTables(t)
	first := ingestVersioned(t, versionedItem("43", "acp/opencode"))
	version := versionsOf(t, first)["acp/opencode"]
	forceItemState(t, version, "needs_human", 1)

	ingestVersioned(t, versionedItem("43", "acp/opencode"))
	if state, _ := itemStateAttempts(t, version); state != "needs_human" {
		t.Errorf("a redelivered assignment moved the version to %s", state)
	}
}

func TestAnEditedTaskChangesItsVersions(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	first := ingestVersioned(t, versionedItem("44", "acp/opencode"))
	version := versionsOf(t, first)["acp/opencode"]

	edited := versionedItem("44")
	edited.Description, edited.Revision = "By year and team.", "r2"
	if _, err := testStore.RefreshFromTracker(ctx, edited); err != nil {
		t.Fatal(err)
	}
	item, err := testStore.WorkItem(ctx, version)
	if err != nil || item.Description != "By year and team." {
		t.Errorf("version reads %q (%v), want the edited task", item.Description, err)
	}
}

func TestVersionsWaitForTheFirstToPassItsChecks(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	first := ingestVersioned(t, versionedItem("45", "acp/opencode"))
	version := versionsOf(t, first)["acp/opencode"]
	waits := func() bool {
		t.Helper()
		w, err := testStore.FirstVersionWaits(ctx, version)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	if !waits() {
		t.Error("the version goes ahead of a first version that is still queued")
	}
	forceItemState(t, first, "needs_human", 0)
	if !waits() {
		t.Error("the version goes ahead while the first version waits for an answer")
	}
	forceItemState(t, first, "withdrawn", 0)
	if waits() {
		t.Error("the version waits for a first version nobody works on")
	}
	forceItemState(t, first, "queued", 0)
	if _, err := testStore.OpenShift(ctx, first, "bronze", "agent/vik-45", 5); err != nil {
		t.Fatal(err)
	}
	if waits() {
		t.Error("the version waits although the first version has its Shift")
	}
}

func TestAMergeMakesTheOtherVersionsSuperfluous(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	first := ingestVersioned(t, versionedItem("46", "acp/claude-code", "acp/opencode"))
	versions := versionsOf(t, first)
	merged, other := versions["acp/claude-code"], versions["acp/opencode"]
	unrelated := ingestVersioned(t, versionedItem("47"))

	settleDone(t, merged)
	if got := superseded(t); len(got) != 0 {
		t.Fatalf("a version that ended without a merge supersedes %v", got)
	}
	mergePullRequestOf(t, merged)
	want := []SupersededVersion{
		{WorkItemID: first, MergedID: merged, Reason: CloseReasonAnotherVersionMerged},
		{WorkItemID: other, MergedID: merged, Reason: CloseReasonAnotherVersionMerged},
	}
	if got := superseded(t); !slices.Equal(got, want) {
		t.Fatalf("superseded = %+v, want %+v (never %d)", got, want, unrelated)
	}

	forceItemState(t, first, "awaiting_review", 0)
	for _, id := range []int64{first, other} {
		wd, err := testStore.WithdrawWorkItem(ctx, id, nil, "ploegd:versions", CloseReasonAnotherVersionMerged)
		if err != nil || !wd.Withdrawn {
			t.Fatalf("withdraw %d: %+v %v", id, wd, err)
		}
	}
	if got := superseded(t); len(got) != 0 {
		t.Fatalf("still superseded after the withdrawal: %+v", got)
	}

	if _, _, err := testStore.IngestAssigned(ctx, versionedItem("46", "acp/opencode")); err != nil {
		t.Fatal(err)
	}
	if state, _ := itemStateAttempts(t, other); state != "queued" {
		t.Fatalf("the version is %s after the task was given again, want queued", state)
	}
	if got := superseded(t); len(got) != 0 {
		t.Errorf("a version started again after the merge is stopped again: %+v", got)
	}
}

func TestATaskThatWasTakenBackTakesItsVersionsAlong(t *testing.T) {
	ctx := context.Background()
	for _, reason := range []string{CloseReasonWithdrawnClosed, CloseReasonWithdrawnUnassigned} {
		resetTables(t)
		first := ingestVersioned(t, versionedItem("48", "acp/opencode"))
		version := versionsOf(t, first)["acp/opencode"]
		if _, err := testStore.WithdrawWorkItem(ctx, first, nil, "webhook:vikunja", reason); err != nil {
			t.Fatal(err)
		}
		if got, want := superseded(t), []SupersededVersion{{WorkItemID: version, Reason: reason}}; !slices.Equal(got, want) {
			t.Errorf("%s: superseded = %+v, want %+v", reason, got, want)
		}
	}
	resetTables(t)
	first := ingestVersioned(t, versionedItem("48", "acp/opencode"))
	if _, err := testStore.WithdrawWorkItem(ctx, first, nil, "operator:workbench:alice", CloseReasonWithdrawnByOperator); err != nil {
		t.Fatal(err)
	}
	if got := superseded(t); len(got) != 0 {
		t.Errorf("a person who stopped one version stopped the others too: %+v", got)
	}
}

func TestVersionsOfOneTaskAreNotOtherActiveWork(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	first := ingestVersioned(t, versionedItem("49", "acp/opencode"))
	version := versionsOf(t, first)["acp/opencode"]
	other := ingestVersioned(t, versionedItem("50"))
	for _, id := range []int64{first, version, other} {
		item, err := testStore.WorkItem(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := testStore.OpenShift(ctx, id, "bronze", work.Branch(item), 5); err != nil {
			t.Fatal(err)
		}
		forceItemState(t, id, "active", 0)
	}
	active, err := testStore.ActiveWork(ctx, version)
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].WorkItemID != itoa(other) {
		t.Errorf("active work = %+v, want only work item %d", active, other)
	}
}

func admitVersion(requestID, versionOf, harness string) AdmitOperatorWorkItem {
	return AdmitOperatorWorkItem{RequestID: requestID, Team: "bronze", Target: "app", Title: "Add a filter",
		Description: "By year.", Harness: harness, VersionOf: versionOf}
}

func TestAnAdmissionMakesAVersionOfTheTaskItNames(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	target := work.Target{Forge: "forgejo", Owner: "acme", Repo: "app", BaseBranch: "main"}
	admit := func(in AdmitOperatorWorkItem, target work.Target) (string, error) {
		a, err := testStore.AdmitOperatorWorkItem(ctx, "workbench", "alice", in, target, 5)
		return itoa(a.WorkItemID), err
	}
	first, err := admit(admitVersion("a-1", "", ""), target)
	if err != nil {
		t.Fatal(err)
	}
	second, err := admit(admitVersion("a-2", first, "acp/opencode"), target)
	if err != nil {
		t.Fatal(err)
	}
	third, err := admit(admitVersion("a-3", second, "acp/claude-code"), target)
	if err != nil {
		t.Fatal(err)
	}
	item, err := testStore.WorkItem(ctx, atoi(t, third))
	if err != nil || item.VersionOf != first {
		t.Fatalf("the version of a version is a version of %q (%v), want the first, %s", item.VersionOf, err, first)
	}
	detail, err := testStore.OperatorItem(ctx, atoi(t, second), []string{"bronze"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range detail.Versions {
		ids = append(ids, v.WorkItemID)
	}
	if !slices.Equal(ids, []string{first, second, third}) || detail.Item.VersionOf == nil || *detail.Item.VersionOf != first ||
		detail.Item.Harness == nil || *detail.Item.Harness != "acp/opencode" {
		t.Errorf("detail names versions %v of %v by %v", ids, detail.Item.VersionOf, detail.Item.Harness)
	}

	if _, err := admit(admitVersion("a-4", "999999", ""), target); !errors.Is(err, ErrVersionSourceNotFound) {
		t.Errorf("a version of nothing: %v", err)
	}
	elsewhere := target
	elsewhere.Repo = "other"
	if _, err := admit(admitVersion("a-5", first, ""), elsewhere); !errors.Is(err, ErrVersionMismatch) {
		t.Errorf("a version in another repository: %v", err)
	}
	for i := 4; i <= MaxVersions; i++ {
		if _, err := admit(admitVersion("b-"+itoa(int64(i)), first, ""), target); err != nil {
			t.Fatalf("version %d: %v", i, err)
		}
	}
	if _, err := admit(admitVersion("a-6", first, ""), target); !errors.Is(err, ErrVersionLimit) {
		t.Errorf("version %d: %v, want the limit", MaxVersions+1, err)
	}
	if _, err := admit(admitVersion("a-2", first, "acp/opencode"), target); err != nil {
		t.Errorf("a replayed admission past the limit: %v", err)
	}
}
