package httpapi

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/shiftengine"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func rebaseServer(t *testing.T, policies map[string]work.ForgeFollowUps) *Server {
	t.Helper()
	reset(t)
	log := slog.New(slog.DiscardHandler)
	return &Server{
		Store: testStore, Log: log, LeaseTTL: time.Minute,
		Engine:    &shiftengine.Engine{Store: testStore, Plans: plan.Plans{}, Uniform: true, Log: log},
		FollowUps: policies,
	}
}

func TestAConfirmedConflictQueuesARebaseFollowUpOnTheSameBranch(t *testing.T) {
	s := rebaseServer(t, map[string]work.ForgeFollowUps{"bronze": {RebaseOnConflict: true, MaxRepairs: 2}})
	source := awaitingReviewItem(t, "2397")

	s.RebaseConflicted(context.Background(), "forgejo", "webgrip/ploeg", "agent/vik-2397", 9, "development")

	got := followUps(t, source)
	if len(got) != 1 || got[0].Branch != "agent/vik-2397" || got[0].State != string(work.StateQueued) || got[0].Team != "bronze" {
		t.Fatalf("follow-ups = %+v, want one queued rebase on agent/vik-2397 for bronze", got)
	}
	item, err := testStore.WorkItem(context.Background(), got[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pull request #9", "conflicts with its base branch development", "rebase it onto origin/development", "--force-with-lease", "VIK-2397"} {
		if !strings.Contains(item.Description, want) {
			t.Errorf("rebase brief lacks %q:\n%s", want, item.Description)
		}
	}
	if !strings.HasPrefix(item.Title, "Rebase onto development: ") {
		t.Errorf("title = %q", item.Title)
	}
	if si, err := testStore.LiveShiftForItem(context.Background(), got[0].ID); err != nil || si == nil || si.Branch != "agent/vik-2397" {
		t.Errorf("follow-up shift = %+v (%v), want one on the pull request's branch", si, err)
	}

	s.RebaseConflicted(context.Background(), "forgejo", "webgrip/ploeg", "agent/vik-2397", 9, "development")
	if got := followUps(t, source); len(got) != 1 {
		t.Errorf("follow-ups = %d, want one open rebase per pull request", len(got))
	}
}

func TestAConflictOnATeamThatDoesNotRebaseQueuesNothing(t *testing.T) {
	s := rebaseServer(t, map[string]work.ForgeFollowUps{"bronze": {RepairFailedChecks: true}})
	source := awaitingReviewItem(t, "2398")
	s.RebaseConflicted(context.Background(), "forgejo", "webgrip/ploeg", "agent/vik-2398", 9, "development")
	if got := followUps(t, source); len(got) != 0 {
		t.Errorf("follow-ups = %+v, want none without forgeFollowUps.rebaseOnConflict", got)
	}
}

type toldForge struct {
	provider.ForgeProvider
	told []string
}

func (f *toldForge) Comment(_ context.Context, repo string, pr int, body string) error {
	if repo != "webgrip/ploeg" || pr != 9 {
		return fmt.Errorf("a comment on %s#%d", repo, pr)
	}
	f.told = append(f.told, body)
	return nil
}

func (f *toldForge) Comments(context.Context, string, int) ([]provider.Comment, error) {
	comments := []provider.Comment{{Body: "Looks good."}}
	for _, body := range f.told {
		comments = append(comments, provider.Comment{Body: body})
	}
	return comments, nil
}

func TestAConflictNobodyRebasesAnyMoreIsSaidOnThePullRequest(t *testing.T) {
	ctx := context.Background()
	s := rebaseServer(t, map[string]work.ForgeFollowUps{"bronze": {RebaseOnConflict: true, MaxRepairs: 1}})
	forge := &toldForge{}
	s.Forges = map[string]provider.ForgeProvider{"forgejo": forge}
	source := awaitingReviewItem(t, "2399")
	conflict := func() { s.RebaseConflicted(ctx, "forgejo", "webgrip/ploeg", "agent/vik-2399", 9, "development") }

	conflict()
	conflict()
	if len(forge.told) != 0 {
		t.Fatalf("told %q while a rebase is queued", forge.told)
	}
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET state = 'awaiting_review' WHERE source_work_item_id = $1`, source); err != nil {
		t.Fatal(err)
	}
	conflict()
	conflict()

	if len(forge.told) != 1 {
		t.Fatalf("told %q, want one comment however often the conflict is confirmed", forge.told)
	}
	for _, want := range []string{"conflicts with `development` again", "allows 1 repair(s) per pull request", "take Ploeg's account off the task and assign it again"} {
		if !strings.Contains(forge.told[0], want) {
			t.Errorf("the comment lacks %q:\n%s", want, forge.told[0])
		}
	}
}
