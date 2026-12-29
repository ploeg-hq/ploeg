package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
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
	reviews  []time.Time
	written  []map[string]any
	versions []map[string]any
	writers  []string
	seen     []string
	opener   string
	replies  []written
}

func newGitLabReview(t *testing.T, branch string) *gitlabReview {
	t.Helper()
	reset(t)
	if _, err := testPool.Exec(context.Background(), "DELETE FROM forge_deliveries"); err != nil {
		t.Fatal(err)
	}
	review := &gitlabReview{t: t, branch: branch}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if note, awarded := strings.CutSuffix(r.URL.Path, "/award_emoji"); awarded && r.Method == http.MethodPost {
			review.seen = append(review.seen, note[strings.LastIndex(note, "/")+1:]+" "+r.URL.Query().Get("name"))
			w.WriteHeader(http.StatusCreated)
			return
		}
		if discussion, replied := strings.CutSuffix(r.URL.Path, "/notes"); replied && r.Method == http.MethodPost && strings.Contains(discussion, "/discussions/") {
			var sent struct{ Body string }
			_ = json.NewDecoder(r.Body).Decode(&sent)
			id, _ := strconv.Atoi(discussion[strings.LastIndex(discussion, "/")+1:])
			review.replies = append(review.replies, written{id: id, text: sent.Body})
			w.WriteHeader(http.StatusCreated)
			return
		}
		if r.Method == http.MethodPost {
			var sent struct{ Body string }
			_ = json.NewDecoder(r.Body).Decode(&sent)
			review.told = append(review.told, sent.Body)
			w.WriteHeader(http.StatusCreated)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/merge_requests/7") && review.opener != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"iid": 7, "state": "opened", "author": map[string]any{"username": review.opener}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/merge_requests/7/discussions") {
			discussions := []map[string]any{}
			for _, n := range review.written {
				discussions = append(discussions, map[string]any{"id": fmt.Sprint(n["id"]), "individual_note": true, "notes": []any{n}})
			}
			_ = json.NewEncoder(w).Encode(discussions)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/merge_requests/7/versions") {
			_ = json.NewEncoder(w).Encode(review.versions)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/members/all") {
			members := []map[string]any{}
			for _, login := range review.writers {
				members = append(members, map[string]any{"username": login, "access_level": 30, "state": "active"})
			}
			_ = json.NewEncoder(w).Encode(members)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/merge_requests/7/notes") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		notes := []map[string]any{}
		for i := len(review.reviews) - 1; i >= 0; i-- {
			notes = append(notes, map[string]any{"id": 500 + i, "system": true, "body": "left review comments",
				"created_at": review.reviews[i].UTC().Format(time.RFC3339Nano), "author": map[string]any{"username": "dana"}})
		}
		for i := len(review.requests) - 1; i >= 0; i-- {
			notes = append(notes, map[string]any{"id": i + 1, "system": true, "body": "requested changes",
				"created_at": review.requests[i].UTC().Format(time.RFC3339Nano), "author": map[string]any{"username": "dana"}})
		}
		for i := len(review.written) - 1; i >= 0; i-- {
			notes = append(notes, review.written[i])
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
	g.deliverBy("dana", previousState)
}

func (g *gitlabReview) deliverBy(user, previousState string) {
	g.t.Helper()
	g.deliverReview(user, previousState, "requested_changes")
}

func (g *gitlabReview) deliverReview(user, previousState, state string) {
	g.t.Helper()
	reviewer := func(state string) []map[string]any {
		return []map[string]any{{"username": user, "state": state}}
	}
	changes := map[string]any{}
	if previousState != state {
		changes["reviewers"] = map[string]any{"previous": reviewer(previousState), "current": reviewer(state)}
	}
	g.post(map[string]any{
		"object_kind": "merge_request", "project": map[string]any{"path_with_namespace": "webgrip/ploeg"},
		"user": map[string]any{"username": user}, "changes": changes, "reviewers": reviewer(state),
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

func TestALateWebhookForARequestThatWasReadBackIsTheSameRequest(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-773")
	item := awaitingReviewItem(t, "773")
	g.deliverOpened()
	g.requests = append(g.requests, time.Now())
	g.server.HearRequestsForChanges(context.Background(), "gitlab", "webgrip/ploeg", g.branch, 7, "1111aaaa")
	if !g.reworks(item) {
		t.Fatal("the request was not read back from the forge")
	}

	g.deliver("unreviewed")

	if pending, err := testStore.PendingReviews(context.Background(), item); err != nil || pending != 0 {
		t.Fatalf("the late webhook asks for another rework of the same request: %d pending, %v", pending, err)
	}
	g.handBack(item)
	g.requests = append(g.requests, time.Now())
	g.deliver("unreviewed")
	if !g.reworks(item) {
		t.Fatal("the next request for changes was taken for the first one")
	}
}

func TestWhatPloegWritesOnAMergeRequestIsNoReviewersComment(t *testing.T) {
	const serviceAccount = "ploeg-garden-service-account"
	for _, tt := range []struct {
		name, author, note string
		want               int
	}{
		{"a person's comment", "dana", "The opening hours are wrong.", 1},
		{"a note of the service account of a connection made on screen", serviceAccount, "No agent starts on the changes you asked for.", 0},
		{"a usage report by an account nobody configured", "dana", "<!-- ploeg:usage-report -->\n\n### Ploeg usage report", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := newGitLabReview(t, "agent/vik-774")
			g.server.FollowUps = reworkOnly(0, "dana", serviceAccount)
			item := awaitingReviewItem(t, "774")
			connectServiceAccount(t, serviceAccount)

			g.comment(tt.author, tt.note)

			if got := scalar[int](t, `SELECT count(*) FROM work_item_reviews WHERE work_item_id = $1`, item); got != tt.want {
				t.Errorf("%d notes wait for the next agent as a reviewer's, want %d", got, tt.want)
			}
		})
	}
}

func TestAReviewBotSendsNoWorkBackUnlessItsTeamListsIt(t *testing.T) {
	const reviewBot = "group_461_bot_416be4106dfc14cf3153f1af2623e75b"
	for _, tt := range []struct {
		name, reviewer string
		listed         []string
		heard          bool
	}{
		{"a person who may write", "dana", nil, true},
		{"a review bot with a Developer's token", reviewBot, nil, false},
		{"a review bot the Team lists", reviewBot, []string{reviewBot}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := newGitLabReview(t, "agent/vik-776")
			g.server.FollowUps = reworkOnly(0, tt.listed...)
			g.writers = []string{"dana", reviewBot}
			item := awaitingReviewItem(t, "776")

			g.comment(tt.reviewer, "## Walkthrough")
			briefed := scalar[int](t, `SELECT count(*) FROM work_item_reviews WHERE work_item_id = $1`, item)
			g.deliverBy(tt.reviewer, "unreviewed")

			if (briefed == 1) != tt.heard || g.reworks(item) != tt.heard {
				t.Errorf("comments kept for the next agent = %d, sent back = %v, want both only from a reviewer who counts", briefed, g.reworks(item))
			}
		})
	}
}

func TestTheServiceAccountOfAConnectionIsNoPersonOnACard(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-775")
	connectServiceAccount(t, "ploeg-garden-service-account")

	if got := g.server.factsOptions(context.Background()).Bots; !slices.Contains(got, "ploeg-garden-service-account") {
		t.Errorf("accounts Ploeg acts as = %q, want the connection's service account among them", got)
	}
}

func connectServiceAccount(t *testing.T, login string) {
	t.Helper()
	execSQL(t, `INSERT INTO connections (id, port, kind, instance, method, account_id, account, state, created_by, updated_by)
		VALUES ($1, 'forge', 'gitlab', 'gitlab', 'gitlab_service_account', '460', jsonb_build_object('login', $1::text), 'active', 'test', 'test')`, login)
	t.Cleanup(func() { execSQL(t, `DELETE FROM connections WHERE id = $1`, login) })
}

func TestAReviewerIsToldWhenTheirRequestForChangesStartsNobody(t *testing.T) {
	for name, tc := range map[string]struct {
		arrange func(t *testing.T, item int64)
		said    string
		restart string
	}{
		"the work was sent back as often as its Team allows": {func(t *testing.T, item int64) {
			if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET review_requeues = 3 WHERE id = $1`, item); err != nil {
				t.Fatal(err)
			}
		}, "already sent this work back 3 times", "Take Ploeg's account off the task and assign it again to start"},
		"a person has the work": {func(t *testing.T, item int64) {
			if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET state = 'needs_human' WHERE id = $1`, item); err != nil {
				t.Fatal(err)
			}
		}, "already waits for a person", "Take Ploeg's account off the task and assign it again to start"},
		"the pull request was merged": {func(t *testing.T, item int64) {
			if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET state = 'done' WHERE id = $1`, item); err != nil {
				t.Fatal(err)
			}
		}, "this work is finished", "Take Ploeg's account off the task and assign it again to start"},
		"a person took the task back": {func(t *testing.T, item int64) {
			if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET state = 'withdrawn' WHERE id = $1`, item); err != nil {
				t.Fatal(err)
			}
		}, "taken off Ploeg", "Assign the task to Ploeg again"},
		"a person has work that no tracker holds": {func(t *testing.T, item int64) {
			execSQL(t, `UPDATE work_items SET state = 'needs_human', provider = 'manual' WHERE id = $1`, item)
		}, "already waits for a person", "Ploeg kept the request. Restart it in the application"},
		"work that no tracker holds is finished": {func(t *testing.T, item int64) {
			execSQL(t, `UPDATE work_items SET state = 'done', provider = 'manual' WHERE id = $1`, item)
		}, "this work is finished", "Start new work for it in the application"},
		"a person cancelled work that no tracker holds": {func(t *testing.T, item int64) {
			execSQL(t, `UPDATE work_items SET state = 'withdrawn', provider = 'manual' WHERE id = $1`, item)
		}, "this work was cancelled", "Start new work for it in the application"},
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
			if len(g.told) != 1 || !strings.Contains(g.told[0], tc.said) || !strings.Contains(g.told[0], tc.restart) {
				t.Errorf("the pull request was told %q, want once why nobody starts and what does start an agent", g.told)
			}
		})
	}
}

func TestTheFirstAgentOfAReworkGetsWhatTheReviewerWroteAndWhere(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-774")
	item := awaitingReviewItem(t, "774")
	const id = 5150
	const text = "Move it to Monday."
	position := map[string]any{"old_path": "src/delivery.js", "new_path": "src/delivery.js", "old_line": nil, "new_line": 4, "line_range": nil}
	g.written = []map[string]any{
		{"id": 5149, "body": "Not mine to ask for.", "author": map[string]any{"username": "someone"}},
		{"id": id, "body": text, "position": position, "author": map[string]any{"username": "dana"}},
	}
	g.requests = append(g.requests, time.Now())

	g.deliver("unreviewed")
	shift, err := testStore.LiveShiftForItem(context.Background(), item)
	if err != nil || shift == nil {
		t.Fatalf("no rework is running: %v", err)
	}
	briefed := func() string {
		notes, err := testStore.ShiftReviews(context.Background(), shift.ID, 1)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, f := range reviewBriefing(notes) {
			b.WriteString(f.Role + "\n" + f.Findings + "\n")
		}
		return b.String()
	}
	first := briefed()
	if !strings.Contains(first, text) || !strings.Contains(first, "On src/delivery.js, line 4:") {
		t.Errorf("before the comment's own webhook arrived the first Run is briefed with\n%s\nwant the comment and its place", first)
	}
	if strings.Contains(first, "Not mine to ask for.") || strings.Contains(first, "read the pull request's review comments") {
		t.Errorf("briefed with\n%s\nwant only the reviewer's comments, and no pointer to what a reading Run cannot open", first)
	}

	delivered := func(action string, id int, text string, line int) {
		g.post(map[string]any{
			"object_kind": "note", "project": map[string]any{"path_with_namespace": "webgrip/ploeg"}, "user": map[string]any{"username": "dana"},
			"object_attributes": map[string]any{"id": id, "action": action, "note": text, "noteable_type": "MergeRequest",
				"position": map[string]any{"old_path": "src/delivery.js", "new_path": "src/delivery.js", "old_line": nil, "new_line": line}},
			"merge_request": map[string]any{"iid": 7, "source_branch": g.branch, "last_commit": map[string]any{"id": "1111aaaa"}},
		})
	}
	delivered("create", id, text, 4)
	delivered("create", id+1, "And name the day.", 9)
	again := briefed()
	if strings.Count(again, text) != 1 {
		t.Errorf("after the comment's own webhook the Run is briefed with\n%s\nwant the comment once", again)
	}
	if !strings.Contains(again, "On src/delivery.js, line 9:") {
		t.Errorf("a comment that only its webhook named is briefed as\n%s\nwant its place with it", again)
	}

	delivered("update", id, "Leave it on Sunday.", 4)
	if edited := briefed(); strings.Contains(edited, text) || !strings.Contains(edited, "Leave it on Sunday.") {
		t.Errorf("after the reviewer edited the comment the Run is briefed with\n%s\nwant the new text only", edited)
	}
}

func TestACommentItsReviewerTookBackReachesNoAgent(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-777")
	item := awaitingReviewItem(t, "777")
	note := func(id int, text string, resolved bool) map[string]any {
		return map[string]any{"id": id, "body": text, "resolvable": true, "resolved": resolved, "author": map[string]any{"username": "dana"}}
	}
	for id, text := range map[int]string{5001: "Round up.", 5002: "Rename it.", 5003: "Add a test."} {
		g.post(map[string]any{
			"object_kind": "note", "project": map[string]any{"path_with_namespace": "webgrip/ploeg"}, "user": map[string]any{"username": "dana"},
			"object_attributes": map[string]any{"id": id, "action": "create", "note": text, "noteable_type": "MergeRequest"},
			"merge_request":     map[string]any{"iid": 7, "source_branch": g.branch, "last_commit": map[string]any{"id": "1111aaaa"}},
		})
	}
	g.written = []map[string]any{note(5001, "Round up.", true), note(5003, "Add a test.", false)}
	g.requests = append(g.requests, time.Now())
	g.deliver("unreviewed")
	if !g.reworks(item) {
		t.Fatal("no rework is running")
	}

	code, claim := postClaim(t, g.ploeg, `{"team":"bronze","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)

	if code != http.StatusOK {
		t.Fatalf("claim = %d", code)
	}
	briefed := fmt.Sprint(claim.Briefing)
	if !strings.Contains(briefed, "Add a test.") {
		t.Errorf("the comment that stands is missing from\n%s", briefed)
	}
	for _, gone := range []string{"Round up.", "Rename it."} {
		if strings.Contains(briefed, gone) {
			t.Errorf("the agent still reads %q, which was resolved or deleted, in\n%s", gone, briefed)
		}
	}
}

func TestARedPipelineAfterAPersonsRebaseIsStillTheAgentsToRepair(t *testing.T) {
	const delivered, pushed = "aaaa1111", "bbbb2222"
	version := func(head, patch string) map[string]any {
		return map[string]any{"head_commit_sha": head, "patch_id_sha": patch}
	}
	for name, tc := range map[string]struct {
		versions []map[string]any
		repairs  int
	}{
		"only rebased":               {[]map[string]any{version(pushed, "p1"), version(delivered, "p1")}, 1},
		"changed as well":            {[]map[string]any{version(pushed, "p2"), version(delivered, "p1")}, 0},
		"undone to a person's own":   {[]map[string]any{version(pushed, "p2"), version("cccc3333", "p2"), version(delivered, "p1")}, 0},
		"a GitLab without patch ids": {[]map[string]any{version(pushed, ""), version(delivered, "")}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitLabReview(t, "agent/vik-775")
			g.server.FollowUps = enabled(2)
			item := awaitingReviewItem(t, "775")
			recordDelivery(t, item, "builder", "pr_opened", delivered, true)
			g.versions = tc.versions

			g.post(map[string]any{
				"object_kind": "pipeline", "project": map[string]any{"path_with_namespace": "webgrip/ploeg"}, "user": map[string]any{"username": "dana"},
				"object_attributes": map[string]any{"id": 1, "status": "failed", "ref": g.branch, "sha": pushed},
				"merge_request":     map[string]any{"iid": 7, "source_branch": g.branch},
			})

			if got := followUps(t, item); len(got) != tc.repairs {
				t.Errorf("repairs = %+v, want %d", got, tc.repairs)
			}
		})
	}
}
