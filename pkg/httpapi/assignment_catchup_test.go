package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/config"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/vikunja"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/target"
	"github.com/ploeg-hq/ploeg/pkg/trackerbinding"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type assignedBoard struct {
	mu       sync.Mutex
	down     bool
	tasks    map[int]map[string]any
	comments int
}

func (b *assignedBoard) assign(id int, username string, labels ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	titles := []map[string]any{}
	for _, l := range labels {
		titles = append(titles, map[string]any{"title": l})
	}
	b.tasks[id] = map[string]any{"id": id, "title": fmt.Sprintf("Task %d", id), "project_id": 7, "labels": titles,
		"assignees": []map[string]any{{"username": username}}}
}

func (b *assignedBoard) retitle(id int, title string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tasks[id]["title"] = title
}

func (b *assignedBoard) setDown(down bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.down = down
}

func (b *assignedBoard) commented() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.comments
}

func (b *assignedBoard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var id int
	switch _, err := fmt.Sscanf(r.URL.Path, "/tasks/%d", &id); {
	case b.down:
		http.Error(w, "down", http.StatusInternalServerError)
	case strings.HasSuffix(r.URL.Path, "/comments"):
		b.comments++
		_, _ = w.Write([]byte("{}"))
	case r.URL.Path == "/projects/7/tasks" && r.URL.Query().Get("page") == "1":
		all := []map[string]any{}
		for _, t := range b.tasks {
			all = append(all, t)
		}
		_ = json.NewEncoder(w).Encode(all)
	case r.URL.Path == "/projects/7/tasks":
		_, _ = w.Write([]byte("[]"))
	case err == nil && b.tasks[id] != nil:
		_ = json.NewEncoder(w).Encode(b.tasks[id])
	default:
		http.NotFound(w, r)
	}
}

func catchUpServer(t *testing.T) (*Server, *assignedBoard, *bytes.Buffer) {
	t.Helper()
	resetBindings(t)
	ctx := context.Background()
	if _, err := testPool.Exec(ctx, `DELETE FROM tracker_assignment_reads`); err != nil {
		t.Fatal(err)
	}
	board := &assignedBoard{tasks: map[int]map[string]any{}}
	srv := httptest.NewServer(board)
	t.Cleanup(srv.Close)
	table := target.Table{
		Rules:   []target.Rule{{Scope: "7", Default: "app", Allow: []string{"app"}, Tracker: "vikunja"}},
		Targets: map[string]work.Target{"app": {Owner: "acme", Repo: "app"}},
	}
	resolver, err := target.New(table, "forgejo")
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	reg := &trackerbinding.Registry{Store: testStore, Static: table, DefaultForge: "forgejo", Live: target.NewLive(resolver), Log: log}
	vik := &vikunja.Provider{BaseURL: srv.URL, Token: "tk", HC: srv.Client(), TeamMap: map[string]string{"builder": "silver"}}
	return &Server{Store: testStore, Log: log, Targets: reg.Live, TrackerBindings: &TrackerBindings{Registry: reg},
		Trackers: map[string]provider.TrackerProvider{"vikunja": vik}}, board, logs
}

func heldItem(t *testing.T, externalID string) (string, string) {
	t.Helper()
	_, item, err := testStore.TrackerWorkItemID(context.Background(), "vikunja", externalID)
	if err != nil {
		return "", ""
	}
	return item.Team, string(item.State)
}

func TestAnAssignmentWhoseWebhookWasLostIsHandedOverOnTheNextRead(t *testing.T) {
	s, board, logs := catchUpServer(t)
	ctx := context.Background()
	board.assign(9001, "builder")
	s.CatchUpAssignments(ctx)
	if team, _ := heldItem(t, "9001"); team != "" {
		t.Fatal("an assignment older than Ploeg's first read of the board started work")
	}
	if !strings.Contains(logs.String(), "before Ploeg first read this board") || !strings.Contains(logs.String(), "9001") {
		t.Fatalf("the first read does not name the older assignment: %s", logs)
	}
	board.assign(9002, "builder")
	board.assign(9003, "a-person")
	s.CatchUpAssignments(ctx)
	if team, state := heldItem(t, "9002"); team != "silver" || state != "queued" {
		t.Fatalf("lost assignment = %q/%q, want queued for silver", team, state)
	}
	for _, id := range []string{"9001", "9003"} {
		if team, _ := heldItem(t, id); team != "" {
			t.Errorf("task %s became work", id)
		}
	}
	if !strings.Contains(logs.String(), "never reached Ploeg by webhook") {
		t.Fatalf("nothing tells the administrator the webhook is missing: %s", logs)
	}
}

type boundBoard struct {
	trackerbinding.Store
	revision int64
	state    string
}

func (b *boundBoard) set(t *testing.T, reg *trackerbinding.Registry, state string) {
	t.Helper()
	b.revision++
	b.state = state
	if err := reg.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (b *boundBoard) TrackerBindingRevision(context.Context) (int64, error) { return b.revision, nil }

func (b *boundBoard) LiveTrackerBindings(context.Context) ([]store.TrackerBinding, error) {
	return []store.TrackerBinding{{ID: 1, Team: "silver", Connection: "tasks", ScopeID: "7", State: b.state,
		TrackerBindingFields: store.TrackerBindingFields{Default: "app"}}}, nil
}

func (b *boundBoard) SetTrackerBindingState(context.Context, int64, string, store.BindingStateChange, string) (bool, error) {
	return true, nil
}

type switchedTarget struct{ registered bool }

func (s *switchedTarget) RuntimeTarget(string) (trackerbinding.RuntimeTarget, bool) {
	return trackerbinding.RuntimeTarget{}, false
}

func (s *switchedTarget) ActiveRuntimeTargets() map[string]work.Target {
	if !s.registered {
		return nil
	}
	return map[string]work.Target{"app": {Owner: "acme", Repo: "app"}}
}

func TestATaskTakenBackAndAssignedAgainStartsWithoutItsWebhook(t *testing.T) {
	s, board, _ := catchUpServer(t)
	ctx := context.Background()
	s.CatchUpAssignments(ctx)
	withdraw := func(id, reason, ago string) {
		t.Helper()
		item, _, err := testStore.TrackerWorkItemID(ctx, "vikunja", id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := testStore.WithdrawWorkItem(ctx, item, nil, "test", reason); err != nil {
			t.Fatal(err)
		}
		if _, err := testPool.Exec(ctx, `UPDATE work_items SET updated_at = now() - $2::interval WHERE id = $1`, item, ago); err != nil {
			t.Fatal(err)
		}
	}
	readAgo := func(ago string) {
		t.Helper()
		if _, err := testPool.Exec(ctx, `UPDATE tracker_assignment_reads SET read_at = now() - $1::interval`, ago); err != nil {
			t.Fatal(err)
		}
	}
	state := func(id string) string { _, state := heldItem(t, id); return state }
	for id := 9021; id <= 9024; id++ {
		board.assign(id, "builder")
	}
	s.CatchUpAssignments(ctx)

	readAgo("10 minutes")
	withdraw("9021", store.CloseReasonWithdrawnUnassigned, "5 minutes")
	withdraw("9022", store.CloseReasonWithdrawnByOperator, "5 minutes")
	withdraw("9023", store.CloseReasonWithdrawnUnassigned, "1 hour")
	withdraw("9024", store.CloseReasonWithdrawnUnassigned, "1 second")
	s.CatchUpAssignments(ctx)
	for id, want := range map[string]string{"9021": "queued", "9022": "withdrawn", "9023": "withdrawn", "9024": "withdrawn"} {
		if got := state(id); got != want {
			t.Errorf("task %s is %s, want %s", id, got, want)
		}
	}

	if _, err := testPool.Exec(ctx, `UPDATE work_items SET updated_at = now() - interval '2 minutes' WHERE external_id = '9024'`); err != nil {
		t.Fatal(err)
	}
	s.CatchUpAssignments(ctx)
	if got := state("9024"); got != "queued" {
		t.Errorf("the next read left the task withdrawn just before the last one %s, want queued", got)
	}
}

// slowBoard is a tracker whose items changed after its board was read.
type slowBoard struct {
	*vikunja.Provider
	takenBack string
	unread    bool
}

func (b slowBoard) TakenBack(_ context.Context, externalID string) (bool, error) {
	if b.unread {
		return false, errors.New("busy")
	}
	return externalID == b.takenBack, nil
}

func TestATaskTakenBackWithoutItsWebhookStops(t *testing.T) {
	s, board, logs := catchUpServer(t)
	ctx := context.Background()
	s.CatchUpAssignments(ctx)
	for id := 9031; id <= 9034; id++ {
		board.assign(id, "builder")
	}
	s.CatchUpAssignments(ctx)
	state := func(id string) string { _, state := heldItem(t, id); return state }
	for id := 9031; id <= 9034; id++ {
		board.assign(id, "a-person")
	}
	vik := s.Trackers["vikunja"].(*vikunja.Provider)
	mark := func(id, change string) {
		t.Helper()
		if _, err := testPool.Exec(ctx, change, id); err != nil {
			t.Fatal(err)
		}
	}
	mark("9033", `UPDATE work_items SET review_requeues = 1 WHERE provider = 'vikunja' AND external_id = $1`)
	mark("9034", `INSERT INTO audit_log (actor, action, work_item_id, detail)
		SELECT 'operator', 'work_item.requeued', id, '{}' FROM work_items WHERE provider = 'vikunja' AND external_id = $1`)

	s.Trackers["vikunja"] = slowBoard{Provider: vik, unread: true}
	s.CatchUpAssignments(ctx)
	if got := state("9031"); got != "queued" {
		t.Fatalf("a task whose assignment could not be read is %s, want queued", got)
	}
	s.Trackers["vikunja"] = slowBoard{Provider: vik, takenBack: "9031"}
	s.CatchUpAssignments(ctx)
	for id, want := range map[string]string{"9031": "withdrawn", "9032": "queued", "9033": "queued", "9034": "queued"} {
		if got := state(id); got != want {
			t.Errorf("task %s is %s, want %s", id, got, want)
		}
	}
	if !strings.Contains(logs.String(), "never heard of it by webhook") {
		t.Errorf("nothing says why task 9031 stopped: %s", logs)
	}
}

func TestATaskTakenBackWhileALongListIsHandedOverStartsNothing(t *testing.T) {
	s, board, logs := catchUpServer(t)
	ctx := context.Background()
	s.CatchUpAssignments(ctx)
	board.assign(9011, "builder")
	board.assign(9012, "builder")
	vik := s.Trackers["vikunja"].(*vikunja.Provider)
	s.Trackers["vikunja"] = slowBoard{Provider: vik, takenBack: "9011"}
	s.CatchUpAssignments(ctx)
	if team, _ := heldItem(t, "9011"); team != "" {
		t.Fatal("a task somebody took back became work")
	}
	if team, _ := heldItem(t, "9012"); team != "silver" {
		t.Fatalf("the task beside it went to %q, want silver", team)
	}
	if !strings.Contains(logs.String(), "taken back since") {
		t.Errorf("nothing says why task 9011 did not start: %s", logs)
	}
	s.Trackers["vikunja"] = vik
	s.CatchUpAssignments(ctx)
	if team, _ := heldItem(t, "9011"); team != "silver" {
		t.Fatalf("assigned again, the task went to %q, want silver", team)
	}
}

func TestATaskAssignedWhileItsBoardRoutedNothingStartsWhenTheBoardIsBack(t *testing.T) {
	s, board, logs := catchUpServer(t)
	ctx := context.Background()
	reg := s.TrackerBindings.Registry
	repository := &switchedTarget{registered: true}
	bound := &boundBoard{state: store.BindingAwaitingWebhook}
	reg.Store, reg.Runtime, reg.Static = bound, repository, target.Table{}
	reg.Config = &config.File{Teams: map[string]config.Team{"silver": {}}}
	reg.Connections = trackerbinding.StaticConnections{"tasks": {ID: "tasks", Kind: "vikunja", State: trackerbinding.ConnectionActive}}
	s.Connections = &Connections{Boards: []ConnectionBoard{{Tracker: "vikunja", Name: "App", Default: "app"}}}
	s.Connections.RecordBoards("vikunja", map[string]BoardWiring{"App": {ProjectID: "7", Webhook: BoardWebhookPresent}}, time.Now())
	bound.set(t, reg, store.BindingAwaitingWebhook)
	s.CatchUpAssignments(ctx)

	repository.registered = false
	bound.set(t, reg, store.BindingAwaitingWebhook)
	board.assign(9011, "builder")
	s.CatchUpReturnedBoards(ctx)
	if team, _ := heldItem(t, "9011"); team != "" {
		t.Fatal("a task started while nobody had registered its repository")
	}

	repository.registered = true
	bound.set(t, reg, store.BindingInvalid)
	s.CatchUpReturnedBoards(ctx)

	if team, state := heldItem(t, "9011"); team != "silver" || state != "queued" {
		t.Fatalf("task = %q/%q after the board came back, want queued for silver: %s", team, state, logs)
	}
	view, _ := connectionBoard(s.Connections, s.Connections.Boards[0], nil)
	if view.Webhook != BoardWebhookPresent {
		t.Errorf("webhook = %q, want present: the assignment did arrive, Ploeg could not act on it", view.Webhook)
	}
}

func TestAnAssignmentRoutingRefusesIsAnsweredOnce(t *testing.T) {
	s, board, _ := catchUpServer(t)
	ctx := context.Background()
	s.CatchUpAssignments(ctx)
	board.assign(9004, "builder", "repo/unknown")
	s.CatchUpAssignments(ctx)
	s.CatchUpAssignments(ctx)
	if team, _ := heldItem(t, "9004"); team != "" || board.commented() != 1 {
		t.Fatalf("team %q, %d comments; want a refusal explained once", team, board.commented())
	}

	board.assign(9005, "builder", "repo/unknown")
	refused := work.WorkItem{Provider: "vikunja", ExternalID: "9005", Team: "silver"}
	if err := testStore.RefuseRoute(ctx, refused, target.RefusalLabelUnregistered, "refused by its webhook", nil, false); err != nil {
		t.Fatal(err)
	}
	s.CatchUpAssignments(ctx)
	if board.commented() != 1 {
		t.Fatal("an assignment its webhook already had refused was refused again")
	}
}

func TestAFailedReadForgetsNothing(t *testing.T) {
	s, board, _ := catchUpServer(t)
	ctx := context.Background()
	s.CatchUpAssignments(ctx)
	board.assign(9006, "builder")
	board.setDown(true)
	s.CatchUpAssignments(ctx)
	board.setDown(false)
	s.CatchUpAssignments(ctx)
	if team, _ := heldItem(t, "9006"); team != "silver" {
		t.Fatal("an assignment made while the tracker did not answer was never handed over")
	}
}

func TestAHandOverThatFailsIsTriedAgainOnTheNextRead(t *testing.T) {
	s, board, _ := catchUpServer(t)
	ctx := context.Background()
	s.CatchUpAssignments(ctx)
	board.assign(9007, "builder")
	board.retitle(9007, "a title PostgreSQL refuses\x00")
	s.CatchUpAssignments(ctx)
	if team, _ := heldItem(t, "9007"); team != "" {
		t.Fatal("the fixture's title was stored; this test needs a hand-over that fails")
	}
	board.retitle(9007, "Task 9007")
	s.CatchUpAssignments(ctx)
	if team, _ := heldItem(t, "9007"); team != "silver" {
		t.Fatal("a hand-over that failed once was never tried again")
	}
}

func TestAWebhookWhoseAssignmentsDoNotArriveIsNotReportedAsWorking(t *testing.T) {
	s, board, _ := catchUpServer(t)
	ctx := context.Background()
	configured := ConnectionBoard{Tracker: "vikunja", Name: "App", Default: "app"}
	s.Connections = &Connections{Boards: []ConnectionBoard{configured}}
	webhook := func() string {
		s.Connections.RecordBoards("vikunja", map[string]BoardWiring{"App": {ProjectID: "7", Webhook: BoardWebhookPresent}}, time.Now())
		view, _ := connectionBoard(s.Connections, configured, nil)
		return view.Webhook
	}
	board.assign(9008, "builder")
	s.CatchUpAssignments(ctx)
	if got := webhook(); got != BoardWebhookPresent {
		t.Fatalf("webhook = %q after the first read, want present: those assignments are older than Ploeg's watch", got)
	}
	board.assign(9009, "builder")
	s.CatchUpAssignments(ctx)
	if got := webhook(); got != BoardWebhookUndelivered {
		t.Fatalf("webhook = %q after an assignment that never arrived, want undelivered", got)
	}
	s.CatchUpAssignments(ctx)
	if got := webhook(); got != BoardWebhookUndelivered {
		t.Fatalf("webhook = %q after a read with nothing new, want undelivered until an assignment arrives", got)
	}
	board.assign(9010, "builder")
	if _, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: "9010", Team: "silver"}); err != nil {
		t.Fatal(err)
	}
	s.CatchUpAssignments(ctx)
	if got := webhook(); got != BoardWebhookPresent {
		t.Fatalf("webhook = %q after an assignment that arrived, want present", got)
	}
}
