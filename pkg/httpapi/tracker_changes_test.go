package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/boardview"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/clickup"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	ploegClickUpUser  = 4242
	personClickUpUser = 7
)

var clickupDeliveries atomic.Int64

type clickupTicket struct {
	mu                          sync.Mutex
	name, description, status   string
	revision                    int64
	comments                    []map[string]any
	commentsBroken, taskMissing bool
}

func (c *clickupTicket) edit(name, description string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.name, c.description, c.revision = name, description, c.revision+1
}

func (c *clickupTicket) move(status string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status, c.revision = status, c.revision+1
}

func (c *clickupTicket) breakReads() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.taskMissing = true
}

func (c *clickupTicket) breakComments() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commentsBroken = true
}

func (c *clickupTicket) say(user int, username, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(user, username, text)
}

func (c *clickupTicket) record(user int, username, text string) {
	c.comments = append([]map[string]any{{"comment_text": text, "date": fmt.Sprint(time.Now().UnixMilli()),
		"user": map[string]any{"id": user, "username": username}}}, c.comments...)
}

func (c *clickupTicket) written() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, comment := range c.comments {
		if comment["user"].(map[string]any)["id"] == ploegClickUpUser {
			out = append(out, comment["comment_text"].(string))
		}
	}
	return out
}

func (c *clickupTicket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case r.URL.Path == "/user":
		_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]any{"id": ploegClickUpUser, "username": "ploeg"}})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comment"):
		var body struct {
			CommentText string `json:"comment_text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.record(ploegClickUpUser, "ploeg", body.CommentText)
	case strings.HasSuffix(r.URL.Path, "/comment"):
		if c.commentsBroken {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"comments": c.comments})
	case c.taskMissing:
		http.Error(w, "unavailable", http.StatusBadGateway)
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/task/"), "name": c.name,
			"text_content": c.description, "description": c.description, "date_updated": fmt.Sprint(c.revision),
			"status": map[string]string{"status": c.status, "type": "custom"}, "list": map[string]string{"id": "10"}})
	}
}

func ticketFixture(t *testing.T) (requeueFixture, *clickupTicket, func(event, field string)) {
	t.Helper()
	f := newRequeueFixture(t)
	ticket := &clickupTicket{name: "Opening hours", description: "Open until 17:00.", status: "to do", revision: 1}
	api := httptest.NewServer(ticket)
	t.Cleanup(api.Close)
	trackers := map[string]provider.TrackerProvider{"clickup": &clickup.Provider{Secret: testTrackerSecret, DefaultTeam: "bronze",
		BaseURL: api.URL, Token: "fixture", Log: slog.New(slog.DiscardHandler)}}
	f.server.Trackers, f.engine.Trackers = trackers, trackers
	hook := func(event, field string) {
		t.Helper()
		body := fmt.Sprintf(`{"event":%q,"task_id":"cu1","history_items":[{"id":"h%d","field":%q,"after":{"id":%d,"username":"ploeg"}}]}`,
			event, clickupDeliveries.Add(1), field, ploegClickUpUser)
		w := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(w, signedTrackerHook("clickup", body))
		if w.Code != http.StatusAccepted {
			t.Fatalf("%s: HTTP %d %s", event, w.Code, w.Body)
		}
	}
	hook("taskAssigneeUpdated", "assignee_add")
	return f, ticket, hook
}

func (f requeueFixture) ask(t *testing.T, id int64, question string) {
	t.Helper()
	ctx := context.Background()
	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 0)
	if err != nil || run == nil {
		t.Fatalf("claim builder: %v", err)
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(work.OutcomeNoChangeNeeded, "asked", "", nil, nil, nil).
		WithBlackboard(nil, nil, []harness.Question{{To: harness.AskPerson, Text: question}}, nil)); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func trackedID(t *testing.T) int64 {
	t.Helper()
	id, err := testStore.TrackedWorkItem(context.Background(), "clickup", "cu1")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func trackedItem(t *testing.T) work.WorkItem {
	t.Helper()
	item, err := testStore.WorkItem(context.Background(), trackedID(t))
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func briefedQuestions(t *testing.T) []harness.BriefedQuestion {
	t.Helper()
	ctx := context.Background()
	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 0)
	if err != nil || run == nil {
		t.Fatalf("claim builder after the re-assignment: %v", err)
	}
	var shift int64
	if err := testPool.QueryRow(ctx, `SELECT max(id) FROM shifts`).Scan(&shift); err != nil {
		t.Fatal(err)
	}
	_, questions, err := testStore.FindingsBrief(ctx, shift, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	return questions
}

func TestAnAnswerWrittenOnTheClickUpTaskReachesTheNextRun(t *testing.T) {
	f, ticket, hook := ticketFixture(t)
	ticket.say(personClickUpUser, "robin", "Written before anyone asked.")
	id := trackedID(t)
	f.ask(t, id, "Which day do we close early?")

	posted := ticket.written()
	if len(posted) != 1 || !strings.Contains(posted[0], "Which day do we close early?") || !strings.Contains(posted[0], "Answer in a comment on this task") {
		t.Fatalf("the question on the task = %q", posted)
	}
	time.Sleep(2 * time.Millisecond)
	ticket.say(personClickUpUser, "robin", "Friday.")
	ticket.say(personClickUpUser, "robin", "At 16:00.")
	hook("taskAssigneeUpdated", "assignee_add")

	questions := briefedQuestions(t)
	if len(questions) != 1 || questions[0].Answer != "Friday.\n\nAt 16:00." || questions[0].AnsweredBy != harness.AnsweredOnTracker {
		t.Fatalf("the next Run is briefed with %+v", questions)
	}
	var actor string
	if err := testPool.QueryRow(context.Background(), `SELECT actor FROM audit_log WHERE work_item_id = $1 AND action = 'question.answered'`, id).Scan(&actor); err != nil || actor != "webhook:clickup:robin" {
		t.Fatalf("answer is audited as %q, %v", actor, err)
	}
}

func TestALongAnswerOnTheTaskFitsTheBriefing(t *testing.T) {
	f, ticket, hook := ticketFixture(t)
	f.ask(t, trackedID(t), "Which day do we close early?")
	time.Sleep(2 * time.Millisecond)
	ticket.say(personClickUpUser, "robin", "Friday. "+strings.Repeat("Because it is quiet. ", 400))
	hook("taskAssigneeUpdated", "assignee_add")
	questions := briefedQuestions(t)
	text, section := boardview.Questions(questions, true)
	if section.Omitted != 0 || !strings.Contains(text, "Friday. Because") || !strings.Contains(text, "…") {
		t.Fatalf("the briefing leaves the answer out or hides that it is cut: %+v\n%s", section, text)
	}
}

func TestAQuestionNobodyAnsweredOnTheTaskStaysOpen(t *testing.T) {
	for name, silence := range map[string]func(*clickupTicket){
		"only Ploeg commented": func(*clickupTicket) {},
		"the comments could not be read": func(c *clickupTicket) {
			c.say(personClickUpUser, "robin", "Friday.")
			c.breakComments()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, ticket, hook := ticketFixture(t)
			f.ask(t, trackedID(t), "Which day do we close early?")
			silence(ticket)
			hook("taskAssigneeUpdated", "assignee_add")
			if questions := briefedQuestions(t); len(questions) != 1 || questions[0].Answer != "" {
				t.Fatalf("the next Run is briefed with %+v", questions)
			}
		})
	}
}

func TestAnAnswerOnTheOperatorAPIOutranksALaterComment(t *testing.T) {
	f, ticket, hook := ticketFixture(t)
	id := trackedID(t)
	f.ask(t, id, "Which day do we close early?")
	parked, ok, err := testStore.ParkedOnQuestion(context.Background(), id)
	if err != nil || !ok || len(parked.Waiting) != 1 {
		t.Fatalf("parked = %+v, %v, %v", parked, ok, err)
	}
	if _, err := testStore.AnswerQuestion(context.Background(), id, nil, store.QuestionAnswerCommand{Consumer: "workbench", CommandID: "a1",
		Actor: "operator:workbench:alice", QuestionID: parked.Waiting[0], Answer: "Saturday."}); err != nil {
		t.Fatal(err)
	}
	ticket.say(personClickUpUser, "robin", "Friday.")
	hook("taskAssigneeUpdated", "assignee_add")
	if questions := briefedQuestions(t); len(questions) != 1 || questions[0].Answer != "Saturday." {
		t.Fatalf("the next Run is briefed with %+v", questions)
	}
}

func TestAnEditedClickUpTaskReachesTheWorkPloegHolds(t *testing.T) {
	ctx := context.Background()
	_, ticket, hook := ticketFixture(t)
	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 0)
	if err != nil || run == nil {
		t.Fatalf("claim builder: %v", err)
	}
	before := trackedItem(t)

	ticket.move("in progress")
	hook("taskUpdated", "status")
	if after := trackedItem(t); after.Revision != before.Revision {
		t.Fatalf("a status change moved the revision a running agent is told about: %q, was %q", after.Revision, before.Revision)
	}

	ticket.edit("Opening hours in December", "Open until 21:00.")
	hook("taskUpdated", "content")
	after := trackedItem(t)
	if after.Title != "Opening hours in December" || after.Description != "Open until 21:00." || after.Revision == before.Revision {
		t.Fatalf("after the edit the Work Item reads %q / %q at revision %q", after.Title, after.Description, after.Revision)
	}
	if after.State != work.StateActive {
		t.Fatalf("the edit moved the Work Item to %q", after.State)
	}
	if n := countRows(t, `SELECT count(*) FROM audit_log WHERE work_item_id = $1 AND action = 'work_item.refreshed'`, trackedID(t)); n != 1 {
		t.Fatalf("work_item.refreshed events = %d, want one for the edit and none for the status", n)
	}
}

func TestAnEditDoesNotTouchWorkPloegNoLongerHolds(t *testing.T) {
	ctx := context.Background()
	for _, change := range []string{`state = 'done'`, `state = 'withdrawn'`, `operator_owned = true`} {
		t.Run(change, func(t *testing.T) {
			_, ticket, hook := ticketFixture(t)
			if _, err := testPool.Exec(ctx, `UPDATE work_items SET `+change); err != nil {
				t.Fatal(err)
			}
			ticket.edit("Something else", "Something else.")
			hook("taskUpdated", "content")
			if item := trackedItem(t); item.Title != "Opening hours" {
				t.Fatalf("title = %q", item.Title)
			}
		})
	}
}

func TestAnEditPloegCannotReadLeavesTheWorkItem(t *testing.T) {
	_, ticket, hook := ticketFixture(t)
	ticket.edit("Something else", "Something else.")
	ticket.breakReads()
	hook("taskUpdated", "content")
	if item := trackedItem(t); item.Title != "Opening hours" || item.Description != "Open until 17:00." {
		t.Fatalf("the Work Item reads %q / %q", item.Title, item.Description)
	}
}
