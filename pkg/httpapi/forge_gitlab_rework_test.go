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
	server   *Server
	ploeg    http.Handler
	branch   string
	told     []string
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
		if r.Method == http.MethodPost {
			var sent struct{ Body string }
			_ = json.NewDecoder(r.Body).Decode(&sent)
			review.told = append(review.told, sent.Body)
			w.WriteHeader(http.StatusCreated)
			return
		}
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
	review.server = &Server{
		Store: testStore, Log: log, LeaseTTL: time.Minute, WorkerSecurity: &WorkerSecurity{AllowLegacy: true},
		Forges:    map[string]provider.ForgeProvider{"gitlab": &gitlab.Provider{BaseURL: forge.URL, Token: "tok", Secret: followUpSecret, HC: forge.Client()}},
		Engine:    &shiftengine.Engine{Store: testStore, Plans: plan.Plans{}, Uniform: true, Log: log},
		FollowUps: reworkOnly(0, "dana"),
	}
	review.ploeg = review.server.Handler()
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
	g.post(map[string]any{
		"object_kind": "merge_request", "project": map[string]any{"path_with_namespace": "webgrip/ploeg"},
		"user": map[string]any{"username": "dana"}, "changes": changes, "reviewers": reviewer("requested_changes"),
		"object_attributes": map[string]any{"iid": 7, "action": "update", "source_branch": g.branch, "last_commit": map[string]any{"id": "1111aaaa"}},
	})
}

func (g *gitlabReview) deliverOpened() {
	g.t.Helper()
	g.post(map[string]any{
		"object_kind": "merge_request", "project": map[string]any{"path_with_namespace": "webgrip/ploeg"}, "user": map[string]any{"username": "project_1_bot"},
		"object_attributes": map[string]any{"iid": 7, "action": "open", "source_branch": g.branch, "last_commit": map[string]any{"id": "1111aaaa"}},
	})
}

func (g *gitlabReview) post(payload map[string]any) {
	g.t.Helper()
	body, err := json.Marshal(payload)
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

func (g *gitlabReview) comment(user, text string) {
	g.t.Helper()
	g.post(map[string]any{
		"object_kind": "note", "project": map[string]any{"path_with_namespace": "webgrip/ploeg"}, "user": map[string]any{"username": user},
		"object_attributes": map[string]any{"id": time.Now().UnixNano(), "action": "create", "note": text, "noteable_type": "MergeRequest"},
		"merge_request":     map[string]any{"iid": 7, "source_branch": g.branch, "last_commit": map[string]any{"id": "1111aaaa"}},
	})
}

func TestARequestForChangesByASecondReviewerIsHeardThroughTheirComment(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-771")
	item := awaitingReviewItem(t, "771")

	g.comment("dana", "Just looking.")
	if g.reworks(item) {
		t.Fatal("a comment alone sent the work back")
	}

	g.requests = append(g.requests, time.Now().Add(time.Second))
	g.comment("dana", "The surcharge must be 9.50.")
	if !g.reworks(item) {
		t.Fatal("GitLab named no reviewer in a webhook, and the request in its notes was not heard")
	}
}

func TestARequestForChangesWhoseWebhookNeverCameIsReadBack(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-772")
	item := awaitingReviewItem(t, "772")
	g.deliverOpened()
	g.requests = append(g.requests, time.Now())

	g.server.HearRequestsForChanges(context.Background(), "gitlab", "webgrip/ploeg", g.branch, 7, "1111aaaa")
	if !g.reworks(item) {
		t.Fatal("the request was not read back from the forge")
	}
	g.handBack(item)

	g.server.HearRequestsForChanges(context.Background(), "gitlab", "webgrip/ploeg", g.branch, 7, "1111aaaa")
	if g.reworks(item) {
		t.Fatal("the same request sent the work back twice")
	}
}

func TestAReviewerIsToldWhenTheirRequestForChangesStartsNobody(t *testing.T) {
	for name, tc := range map[string]struct {
		arrange func(t *testing.T, item int64)
		said    string
	}{
		"the work was sent back as often as its Team allows": {func(t *testing.T, item int64) {
			if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET review_requeues = 3 WHERE id = $1`, item); err != nil {
				t.Fatal(err)
			}
		}, "already sent this work back 3 times"},
		"a person has the work": {func(t *testing.T, item int64) {
			if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET state = 'needs_human' WHERE id = $1`, item); err != nil {
				t.Fatal(err)
			}
		}, "already waits for a person"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitLabReview(t, "agent/vik-773")
			item := awaitingReviewItem(t, "773")
			tc.arrange(t, item)
			g.requests = append(g.requests, time.Now())

			g.deliver("unreviewed")

			if g.reworks(item) {
				t.Fatal("the request started a rework")
			}
			if len(g.told) != 1 || !strings.Contains(g.told[0], tc.said) || !strings.Contains(g.told[0], "Assign the task again") {
				t.Errorf("the pull request was told %q, want once why nobody starts and what does start an agent", g.told)
			}
		})
	}
}
