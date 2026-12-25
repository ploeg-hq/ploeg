package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	reads                       int
	onRead                      func()
}

func (c *clickupTicket) readsDuring(act func()) int {
	c.mu.Lock()
	before := c.reads
	c.mu.Unlock()
	act()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads - before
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

func (c *clickupTicket) mendReads() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.taskMissing, c.commentsBroken = false, false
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

func (c *clickupTicket) statusType() string {
	if c.status == "complete" {
		return "closed"
	}
	return "custom"
}

func (c *clickupTicket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if c.onRead != nil {
		c.onRead()
	}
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
			"status": map[string]string{"status": c.status, "type": c.statusType()}, "list": map[string]string{"id": "10"}})
	}
}

func ticketHook(event, field string, by int) *http.Request {
	return signedTrackerHook("clickup", fmt.Sprintf(`{"event":%q,"task_id":"cu1","history_items":[{"id":"h%d","field":%q,"user":{"id":%d},"after":{"id":%d,"username":"ploeg"}}]}`,
		event, clickupDeliveries.Add(1), field, by, ploegClickUpUser))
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
		w := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(w, ticketHook(event, field, personClickUpUser))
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

func TestTheAnswerToTheQuestionBeforeTheStartReachesTheAgentsWithItsQuestion(t *testing.T) {
	ctx := context.Background()
	f, ticket, hook := ticketFixture(t)
	id := trackedID(t)
	if _, err := testPool.Exec(ctx, `DELETE FROM agent_runs; DELETE FROM shifts`); err != nil {
		t.Fatal(err)
	}
	asked := store.PremiseCheck{Verdict: store.PremiseAsk, Question: "Which day do we close early, Friday or Saturday?", Reason: "the task names no day"}
	if _, parked, err := testStore.RecordPremiseVerdict(ctx, id, "bronze", "free-model", asked); err != nil || !parked {
		t.Fatalf("parked = %v, %v", parked, err)
	}
	time.Sleep(2 * time.Millisecond)
	ticket.say(personClickUpUser, "robin", "The second one.")
	hook("taskAssigneeUpdated", "assignee_add")

	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 0)
	if err != nil || run == nil {
		t.Fatalf("claim builder after the answer: %v", err)
	}
	briefing := f.server.operatorNotesBriefing(ctx, strconv.FormatInt(id, 10), run.RunToken, 1)
	if len(briefing) != 1 || !strings.Contains(briefing[0].Findings, asked.Question) || !strings.Contains(briefing[0].Findings, "The second one.") {
		t.Fatalf("the builder is briefed with %+v, want the question and its answer", briefing)
	}
	if !strings.Contains(briefing[0].Findings, "webhook:clickup:robin") {
		t.Errorf("the note does not say who answered: %q", briefing[0].Findings)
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

func TestAnEditPloegCouldNotReadIsReadAgain(t *testing.T) {
	ctx := context.Background()
	for name, breakTracker := range map[string]func(*clickupTicket){"task": (*clickupTicket).breakReads, "comments": (*clickupTicket).breakComments} {
		t.Run(name, func(t *testing.T) {
			f, ticket, hook := ticketFixture(t)
			f.server.ReadLater(ctx, time.Now().Add(time.Hour))
			ticket.edit("Opening hours in December", "Open until 21:00.")
			breakTracker(ticket)
			hook("taskUpdated", "content")

			f.server.ReadLater(ctx, time.Now().Add(time.Minute))
			if item := trackedItem(t); item.Title != "Opening hours" {
				t.Fatalf("title = %q while the tracker is still down", item.Title)
			}
			ticket.mendReads()
			f.server.ReadLater(ctx, time.Now().Add(10*time.Minute))
			if item := trackedItem(t); item.Title != "Opening hours in December" || item.Description != "Open until 21:00." {
				t.Fatalf("the edit is lost: the Work Item reads %q / %q", item.Title, item.Description)
			}
		})
	}
}

func TestAHandOverThatCouldNotReadItsTaskWaitsUntilItCan(t *testing.T) {
	ctx := context.Background()
	f, ticket, _ := ticketFixture(t)
	ticket.edit("Opening hours in December", "Open until 21:00.")
	ticket.breakReads()
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, ticketHook("taskAssigneeUpdated", "assignee_add", personClickUpUser))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a hand-over of a task Ploeg could not read answered %d, want 503", w.Code)
	}
	if item := trackedItem(t); item.Title != "Opening hours" || item.Description != "Open until 17:00." {
		t.Fatalf("a hand-over without the task's text left the Work Item at %q / %q", item.Title, item.Description)
	}
	ticket.mendReads()
	f.server.ReadLater(ctx, time.Now().Add(time.Minute))
	if item := trackedItem(t); item.Title != "Opening hours in December" || item.Description != "Open until 21:00." {
		t.Fatalf("the Work Item still reads %q / %q", item.Title, item.Description)
	}
}

func TestACommentOnTheTaskReachesTheRunsThatWorkOnIt(t *testing.T) {
	_, ticket, hook := ticketFixture(t)
	ticket.say(personClickUpUser, "robin", "Only on weekdays.\nopenspec: another-change")
	ticket.say(ploegClickUpUser, "ploeg", "Ploeg took this item.")
	time.Sleep(2 * time.Millisecond)
	ticket.say(8, "sam", "And say so on the contact page.")

	hook("taskAssigneeUpdated", "assignee_add")
	handed := trackedItem(t).Description
	first, second := strings.Index(handed, "> Only on weekdays."), strings.Index(handed, "> And say so on the contact page.")
	if !strings.HasPrefix(handed, "Open until 17:00.\n\n## Comments on the task") || first < 0 || second < first {
		t.Fatalf("the task handed over reads:\n%s", handed)
	}
	if !strings.Contains(handed, "robin, ") || !strings.Contains(handed, "sam, ") || strings.Contains(handed, "Ploeg took this item.") {
		t.Fatalf("the comments do not say who wrote them, or hold Ploeg's own:\n%s", handed)
	}
	if change, err := work.OpenSpecChange(handed); change != "" || err != nil {
		t.Fatalf("a comment chose the OpenSpec change %q, %v", change, err)
	}

	ticket.say(personClickUpUser, "robin", "Not on public holidays.")
	hook("taskCommentPosted", "comment")
	if after := trackedItem(t).Description; !strings.Contains(after, "> Not on public holidays.") {
		t.Fatalf("a comment made while agents work is not on the task:\n%s", after)
	}
}

func TestARunningAgentReadsACommentMadeWhileItWorks(t *testing.T) {
	f, ticket, hook := ticketFixture(t)
	ticket.edit("Opening hours", strings.Repeat("The shop is open on every weekday. ", 80))
	hook("taskUpdated", "content")
	_, claim := postClaim(t, f.server.Handler(), `{"team":"bronze","role":"builder","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	catchUp := func() []work.BoardChange {
		t.Helper()
		code, resp := postBoard(t, f.server.Handler(), claim.RunToken, work.BoardChangesRequest{Checkpoint: work.CatchUpRefresh, Delivery: work.DeliveryFile})
		if code != http.StatusOK {
			t.Fatalf("board: %d", code)
		}
		return resp.Changes
	}

	ticket.say(personClickUpUser, "robin", "Not on public holidays.")
	hook("taskCommentPosted", "comment")
	first := catchUp()
	if len(first) != 1 || first[0].Kind != "work_item_changed" || !strings.Contains(first[0].Untrusted, "Title: Opening hours") ||
		!strings.HasSuffix(first[0].Untrusted, "> Not on public holidays.") {
		t.Fatalf("the agent is told %+v", first)
	}

	ticket.say(personClickUpUser, "robin", "Nor on Mondays.")
	hook("taskCommentPosted", "comment")
	if second := catchUp(); len(second) != 1 || second[0].Cite == first[0].Cite || !strings.HasSuffix(second[0].Untrusted, "> Nor on Mondays.") {
		t.Fatalf("after a second comment the agent is told %+v", second)
	}
}

func TestARunningAgentHearsThatItsTaskWasClosed(t *testing.T) {
	f, ticket, hook := ticketFixture(t)
	_, claim := postClaim(t, f.server.Handler(), `{"team":"bronze","role":"builder","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	ticket.move("complete")
	hook("taskStatusUpdated", "status")

	if item := trackedItem(t); item.State != work.StateActive {
		t.Fatalf("closing the task moved work with a running agent to %q", item.State)
	}
	_, resp := postBoard(t, f.server.Handler(), claim.RunToken, work.BoardChangesRequest{Checkpoint: work.CatchUpRefresh, Delivery: work.DeliveryFile})
	if len(resp.Changes) != 1 || resp.Changes[0].Kind != store.ActionTaskClosed || !strings.Contains(resp.Changes[0].Summary, "push nothing more") {
		t.Fatalf("the agent is told %+v", resp.Changes)
	}
}

func TestCommentsThatDoNotFitLeaveTheOldestOut(t *testing.T) {
	_, ticket, hook := ticketFixture(t)
	ticket.say(personClickUpUser, "robin", "The very first remark.")
	ticket.say(personClickUpUser, "robin", strings.Repeat("a", maxCommentsRunes-100))
	ticket.say(personClickUpUser, "robin", "This is what counts now. "+strings.Repeat("b", 80))
	hook("taskAssigneeUpdated", "assignee_add")
	read := trackedItem(t).Description
	if !strings.Contains(read, "This is what counts now.") || !strings.Contains(read, "2 earlier comment(s) are left out.") || strings.Contains(read, "The very first remark.") {
		t.Fatalf("the comments read:\n%.400s", read)
	}

	ticket.say(personClickUpUser, "robin", "Longer than all room: "+strings.Repeat("c", maxCommentsRunes))
	hook("taskAssigneeUpdated", "assignee_add")
	if read := trackedItem(t).Description; !strings.Contains(read, "Longer than all room:") || !strings.Contains(read, "ccc…") {
		t.Fatalf("one long comment is not cut to fit:\n%.400s", read)
	}
}

func TestCommentsPloegCannotReadNeverStopTheWork(t *testing.T) {
	_, ticket, hook := ticketFixture(t)
	ticket.say(personClickUpUser, "robin", "Only on weekdays.")
	hook("taskAssigneeUpdated", "assignee_add")
	before := trackedItem(t).Description

	ticket.breakComments()
	ticket.edit("Opening hours", "Open until 21:00.")
	hook("taskUpdated", "content")
	if after := trackedItem(t).Description; after != before {
		t.Fatalf("an edit read without its comments replaced the task with:\n%s", after)
	}
	hook("taskAssigneeUpdated", "assignee_add")
	if after := trackedItem(t); after.Description != "Open until 21:00." || after.State != work.StateQueued && after.State != work.StateActive {
		t.Fatalf("the hand-over reads %q in state %q", after.Description, after.State)
	}
}

func TestWorkHandedOverAgainSaysWhatBecameOfItsPullRequest(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	when := at.UTC().Format("2006-01-02 15:04 UTC")
	for name, tc := range map[string]struct {
		facts      store.PullRequestFacts
		role       string
		said       []string
		revertedBy int
	}{
		"merged and reverted": {store.PullRequestFacts{State: "merged", MergedAt: &at}, "reverted earlier", []string{
			"Pull request 77 of this Work Item was merged into the base branch on " + when + ", and pull request 78 took it out again.",
			"Read the title, description and comments of pull request 78 for the reason",
			"make the change in new commits"}, 78},
		"merged": {store.PullRequestFacts{State: "merged", MergedAt: &at}, "merged earlier", []string{
			"Pull request 77 of this Work Item was merged into the base branch on " + when + ". It may have been changed or reverted there since.",
			"look for what is still missing or wrong"}, 0},
		"closed": {store.PullRequestFacts{State: "closed", ClosedAt: &at}, "closed earlier", []string{
			"Pull request 77 of this Work Item was closed without merging on " + when + ". Its branch may still hold those commits.",
			"do not offer the same one again"}, 0},
		"merged in another repository": {store.PullRequestFacts{Repo: "webgrip/shop", State: "merged", MergedAt: &at}, "work in another repository", []string{
			"Pull request 77 of this Work Item was merged on " + when + " in webgrip/shop, which is not the repository you stand in.",
			"Do what the task still asks of this repository"}, 0},
		"open": {store.PullRequestFacts{State: "open"}, "", nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newRequeueFixture(t)
			id := f.item(t, "settled-1")
			facts := tc.facts
			facts.Forge, facts.Number, facts.WorkItemID = "forgejo", 77, id
			facts.Repo = cmp.Or(facts.Repo, "webgrip/ploeg")
			if _, err := testStore.RecordPullRequestFacts(ctx, facts); err != nil {
				t.Fatal(err)
			}
			if tc.revertedBy != 0 {
				if marked, err := testStore.RecordRevert(ctx, store.Revert{Forge: "forgejo", Repo: facts.Repo, Number: tc.revertedBy, MergedAt: &at, Numbers: []int{77}}); err != nil || len(marked) != 1 {
					t.Fatalf("revert marked %v, err %v; want the Work Item", marked, err)
				}
			}
			for _, reopen := range []string{
				`UPDATE shifts SET closed_at = now(), close_reason = 'review_approved', opened_at = now() - interval '1 hour'`,
				`DELETE FROM agent_runs`,
				`UPDATE work_items SET state = 'done'`} {
				if _, err := testPool.Exec(ctx, reopen); err != nil {
					t.Fatal(err)
				}
			}
			f.item(t, "settled-1")
			if _, err := testPool.Exec(ctx, `UPDATE work_items SET target_forge = 'forgejo', target_owner = 'webgrip', target_repo = 'ploeg'`); err != nil {
				t.Fatal(err)
			}
			run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 0)
			if err != nil || run == nil {
				t.Fatalf("claim builder: %v", err)
			}
			briefing, _, _ := f.server.runBriefing(ctx, run)
			if tc.role == "" {
				if len(briefing) != 0 {
					t.Fatalf("the Run is briefed with %+v about a pull request that is still open", briefing)
				}
				return
			}
			if len(briefing) != 1 || briefing[0].Role != tc.role {
				t.Fatalf("the Run is briefed with %+v, want one entry %q", briefing, tc.role)
			}
			for _, want := range tc.said {
				if !strings.Contains(briefing[0].Findings, want) {
					t.Errorf("the Run is not told %q:\n%s", want, briefing[0].Findings)
				}
			}
		})
	}
}

func TestChangesThatLeaveTheTaskAsItWasAreNotReadAgain(t *testing.T) {
	f, ticket, hook := ticketFixture(t)
	status := ticket.readsDuring(func() { hook("taskUpdated", "status") })
	edit := ticket.readsDuring(func() { hook("taskUpdated", "content") })
	if status >= edit {
		t.Errorf("a status change costs %d ClickUp calls and an edit %d; want the task text left unread for the status", status, edit)
	}
	own := ticket.readsDuring(func() {
		f.server.Handler().ServeHTTP(httptest.NewRecorder(), ticketHook("taskCommentPosted", "comment", ploegClickUpUser))
	})
	if own != 0 {
		t.Errorf("Ploeg's own comment costs %d ClickUp calls, want none", own)
	}
}

func TestATaskIsTakenInWhenClickUpStopsWaitingForTheAnswer(t *testing.T) {
	f, ticket, _ := ticketFixture(t)
	if _, err := testPool.Exec(context.Background(), `TRUNCATE work_items CASCADE`); err != nil {
		t.Fatal(err)
	}
	ctx, hangUp := context.WithCancel(context.Background())
	reads := 0
	ticket.onRead = func() {
		if reads++; reads == 2 {
			hangUp()
		}
	}
	f.server.Handler().ServeHTTP(httptest.NewRecorder(), ticketHook("taskAssigneeUpdated", "assignee_add", personClickUpUser).WithContext(ctx))
	if ctx.Err() == nil {
		t.Fatal("the delivery ended before ClickUp hung up")
	}
	if item := trackedItem(t); item.Title != "Opening hours" || item.State != work.StateQueued && item.State != work.StateActive {
		t.Fatalf("the task reads %q in state %q", item.Title, item.State)
	}
}
