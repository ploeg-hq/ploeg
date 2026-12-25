package shiftengine

import (
	"context"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestTheUsageReportLinksTheTaskItsPullRequestWasMadeFor(t *testing.T) {
	ctx := context.Background()
	e := newEngine(reviewPlan())
	target := &work.Target{Forge: "webgrip", Owner: "webgrip", Repo: "ploeg", BaseBranch: "development"}
	ingest := func(item work.WorkItem) int64 {
		t.Helper()
		id, _, err := testStore.IngestAssigned(ctx, item)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	resetTables(t)
	task := ingest(work.WorkItem{Provider: "vikunja", ExternalID: "71", Team: "bronze", Title: "Add [gift] wrap", URL: "https://board.example/tasks/71", Target: target})
	withoutPage := ingest(work.WorkItem{Provider: "vikunja", ExternalID: "72", Team: "bronze", Title: "Paint it", Target: target})
	setItemState(t, task, work.StateAwaitingReview)
	repair := queueRebase(t, task, "agent/vik-71")

	link := "[VIK-71 Add &#91;gift&#93; wrap](https://board.example/tasks/71)"
	for name, tc := range map[string]struct {
		id   int64
		want string
	}{
		"the task itself":                {task, link},
		"a repair of its pull request":   {repair, link},
		"work without a page to open":    {withoutPage, ""},
		"a Work Item that is not stored": {repair + 1000, ""},
	} {
		if got := e.taskOf(ctx, store.ShiftInfo{WorkItemID: tc.id}); got != tc.want {
			t.Errorf("%s: task = %q, want %q", name, got, tc.want)
		}
	}
	if body := usageReport(usageReportInput{Task: link}); !strings.Contains(body, "Made for the task "+link+".") {
		t.Errorf("the report does not name its task:\n%s", body)
	}
}
