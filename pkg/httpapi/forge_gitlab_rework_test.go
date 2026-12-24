package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/gitlab"
	"github.com/ploeg-hq/ploeg/pkg/shiftengine"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type gitlabReview struct {
	t        *testing.T
	ploeg    http.Handler
	branch   string
	requests []time.Time
}

func newGitLabReview(t *testing.T, branch string) *gitlabReview {
	t.Helper()
	reset(t)
	if _, err := testPool.Exec(context.Background(), "DELETE FROM forge_deliveries"); err != nil {
		t.Fatal(err)
	}
	review := &gitlabReview{t: t, branch: branch}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/merge_requests/7/notes") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		notes := []map[string]any{}
		for i := len(review.requests) - 1; i >= 0; i-- {
			notes = append(notes, map[string]any{"id": i + 1, "system": true, "body": "requested changes",
				"created_at": review.requests[i].UTC().Format(time.RFC3339Nano), "author": map[string]any{"username": "dana"}})
		}
		_ = json.NewEncoder(w).Encode(notes)
	}))
	t.Cleanup(forge.Close)
	log := slog.New(slog.DiscardHandler)
	review.ploeg = (&Server{
		Store: testStore, Log: log, LeaseTTL: time.Minute, WorkerSecurity: &WorkerSecurity{AllowLegacy: true},
		Forges:    map[string]provider.ForgeProvider{"gitlab": &gitlab.Provider{BaseURL: forge.URL, Token: "tok", Secret: followUpSecret, HC: forge.Client()}},
		Engine:    &shiftengine.Engine{Store: testStore, Plans: plan.Plans{}, Uniform: true, Log: log},
		FollowUps: reworkOnly(0, "dana"),
	}).Handler()
	return review
}

func (g *gitlabReview) deliver(previousState string) {
	g.t.Helper()
	reviewer := func(state string) []map[string]any {
		return []map[string]any{{"username": "dana", "state": state}}
	}
	changes := map[string]any{}
	if previousState != "requested_changes" {
		changes["reviewers"] = map[string]any{"previous": reviewer(previousState), "current": reviewer("requested_changes")}
	}
	body, err := json.Marshal(map[string]any{
		"object_kind": "merge_request", "project": map[string]any{"path_with_namespace": "webgrip/ploeg"},
		"user": map[string]any{"username": "dana"}, "changes": changes, "reviewers": reviewer("requested_changes"),
		"object_attributes": map[string]any{"iid": 7, "action": "update", "source_branch": g.branch, "last_commit": map[string]any{"id": "1111aaaa"}},
	})
	if err != nil {
		g.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/webhooks/forge/gitlab", bytes.NewReader(body))
	req.Header.Set("X-Gitlab-Token", followUpSecret)
	req.Header.Set("X-Gitlab-Event-UUID", fmt.Sprint(time.Now().UnixNano()))
	rec := httptest.NewRecorder()
	g.ploeg.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		g.t.Fatalf("gitlab webhook returned %d: %s", rec.Code, rec.Body)
	}
}

func (g *gitlabReview) handBack(item int64) {
	g.t.Helper()
	ctx := context.Background()
	shift, err := testStore.LiveShiftForItem(ctx, item)
	if err != nil || shift == nil {
		g.t.Fatalf("no rework is running: %v", err)
	}
	if _, err := testStore.CloseShift(ctx, shift.ID, "plan_exhausted"); err != nil {
		g.t.Fatal(err)
	}
	if _, err := testStore.SettleItem(ctx, item, work.StateAwaitingReview, "pull request updated"); err != nil {
		g.t.Fatal(err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE pull_request_reviews SET received_at = received_at - interval '10 minutes'`); err != nil {
		g.t.Fatal(err)
	}
	for i := range g.requests {
		g.requests[i] = g.requests[i].Add(-10 * time.Minute)
	}
}

func (g *gitlabReview) reworks(item int64) bool {
	g.t.Helper()
	shift, err := testStore.LiveShiftForItem(context.Background(), item)
	if err != nil {
		g.t.Fatal(err)
	}
	return shift != nil
}

func TestASecondRequestForChangesOnGitLabSendsTheWorkBackAgain(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-770")
	item := awaitingReviewItem(t, "770")
	g.requests = append(g.requests, time.Now())
	g.deliver("unreviewed")
	if !g.reworks(item) {
		t.Fatal("the first request for changes sent nothing back")
	}
	g.handBack(item)

	g.deliver("requested_changes")
	if g.reworks(item) {
		t.Fatal("resolving a thread after the rework sent the work back again")
	}

	g.requests = append(g.requests, time.Now())
	g.deliver("requested_changes")
	if !g.reworks(item) {
		t.Fatal("the second request for changes was not heard")
	}
	g.handBack(item)

	g.deliver("requested_changes")
	if g.reworks(item) {
		t.Fatal("resolving a thread after the second rework sent the work back a third time")
	}
}
