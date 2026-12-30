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
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func postMessages(t *testing.T, h http.Handler, token string, req work.RunMessagesRequest) (int, []work.BoardChange) {
	t.Helper()
	code, resp := exchangeMessages(t, h, token, req)
	return code, resp.Changes
}

func exchangeMessages(t *testing.T, h http.Handler, token string, req work.RunMessagesRequest) (int, work.RunMessagesResponse) {
	t.Helper()
	body, _ := json.Marshal(req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+token+"/messages", bytes.NewReader(body)))
	var resp work.RunMessagesResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, resp
}

func cites(changes []work.BoardChange) []string {
	out := []string{}
	for _, c := range changes {
		out = append(out, c.Cite)
	}
	return out
}

func messagesServer(t *testing.T, live bool) (*Server, string) {
	t.Helper()
	reset(t)
	plans, err := plan.Parse(`{"bronze": {"pool": "10", "rounds": [
		{"roles": [{"name": "analyst", "cap": "1"}, {"name": "tests", "cap": "1"}]},
		{"roles": [{"name": "builder", "writes": true, "cap": "3"}]}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	consumers, operator := operatorTestConsumers(t, []string{"bronze"}, false)
	return &Server{Store: testStore, LeaseTTL: time.Minute, Log: slog.New(slog.DiscardHandler), RoleCaps: plans, LiveMessages: live,
		WorkerSecurity: &WorkerSecurity{AllowLegacy: true}, OperatorConfig: OperatorConfig{Consumers: consumers}}, operator
}

func claimBody(role string) string {
	return fmt.Sprintf(`{"team":"bronze","role":%q,"harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`, role)
}

func workItemOfShift(t *testing.T, shiftID int64) (id int64) {
	t.Helper()
	if err := testPool.QueryRow(context.Background(), `SELECT work_item_id FROM shifts WHERE id = $1`, shiftID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func operatorMessages(t *testing.T, s *Server, operator string, id int64) (live bool, said []work.SaidMessage) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/operator/work-items/%d", id), nil)
	req.Header.Set("Authorization", "Bearer "+operator)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail: %d %s", rec.Code, rec.Body)
	}
	var detail struct {
		LiveMessages bool               `json:"liveMessages"`
		Messages     []work.SaidMessage `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	return detail.LiveMessages, detail.Messages
}

// ADR-0220 end to end: what an agent says while it works is on the Work Item
// at once, without a credential and once however often it is sent; what a
// person leaves meanwhile reaches each working Run once, also when another
// Run was briefed with it first; and the catch-up before it finishes leaves
// out what it was told.
func TestRunMessages_CarryWordsBothWaysWhileARunWorks(t *testing.T) {
	s, operator := messagesServer(t, true)
	ctx := context.Background()
	shiftID := shiftFixture(t, "talk", 10, []store.Role{{Name: "analyst", Cap: 1}, {Name: "tests", Cap: 1}})
	item := workItemOfShift(t, shiftID)
	h := s.Handler()
	_, analyst := postClaim(t, h, claimBody("analyst"))
	if !analyst.LiveMessages {
		t.Fatal("the claim does not say that the agent can talk with others")
	}
	if _, err := testStore.AddOperatorNote(ctx, item, nil, store.OperatorNoteCommand{Consumer: "c", CommandID: "n1", Actor: "alice", Text: strings.Repeat("long ", 800)}); err != nil {
		t.Fatal(err)
	}
	_, sibling := postClaim(t, h, claimBody("tests"))

	key := "ghp_" + strings.Repeat("a1B2", 9)
	said := []work.RunMessage{{Key: "1", To: "#41", Text: "The endpoint is POST /orders.\x00"}, {Key: "2", Text: "I found " + key}}
	code, changes := postMessages(t, h, analyst.RunToken, work.RunMessagesRequest{Said: said})
	if code != http.StatusOK || len(changes) != 1 || changes[0].Kind != work.BoardOperatorNote || len(changes[0].Untrusted) < 3900 {
		t.Fatalf("a note another Run was briefed with first is hidden or cut: %d %+v", code, changes)
	}
	if _, briefedAlready := postMessages(t, h, sibling.RunToken, work.RunMessagesRequest{}); len(briefedAlready) != 0 {
		t.Errorf("the Run that was briefed with the note is told again: %+v", briefedAlready)
	}
	if code, again := postMessages(t, h, analyst.RunToken, work.RunMessagesRequest{Said: said, Told: cites(changes)}); code != http.StatusOK || len(again) != 0 {
		t.Errorf("told twice: %d %+v", code, again)
	}
	live, kept := operatorMessages(t, s, operator, item)
	if !live || len(kept) != 2 {
		t.Fatalf("live %v, messages %+v", live, kept)
	}
	if first := kept[0]; first.To != "#41" || first.Text != "The endpoint is POST /orders." || first.Role != "analyst" || first.RunID == "" || first.ShiftID == nil || first.SaidAt.IsZero() {
		t.Errorf("the first message is %+v", first)
	}
	if strings.Contains(kept[1].Text, key) {
		t.Errorf("a message carries a credential: %q", kept[1].Text)
	}
	if _, resp := postBoard(t, h, analyst.RunToken, work.BoardChangesRequest{Checkpoint: work.CatchUpBeforeFinish, Delivery: work.DeliveryPrompt}); len(resp.Changes) != 0 {
		t.Errorf("caught up with what it was told: %+v", resp.Changes)
	}
	many := make([]work.RunMessage, work.MaxRunMessages)
	for i := range many {
		many[i] = work.RunMessage{Key: fmt.Sprintf("more-%d", i), Text: "again"}
	}
	if code, _ := postMessages(t, h, analyst.RunToken, work.RunMessagesRequest{Said: many}); code != http.StatusOK {
		t.Errorf("more messages than a Run may say fail the exchange: %d", code)
	}
	if _, kept := operatorMessages(t, s, operator, item); len(kept) != work.MaxRunMessages {
		t.Errorf("kept %d messages of one Run, want %d", len(kept), work.MaxRunMessages)
	}
}

// A writer that says which files it plans to change is told at once of
// another Work Item that changes one of them too, once per set of files, and
// so is the other.
func TestRunMessages_TellWritersThatPlanTheSameFiles(t *testing.T) {
	s, _ := messagesServer(t, true)
	h := s.Handler()
	var tokens []string
	for _, name := range []string{"one", "two"} {
		shiftFixture(t, name, 10, []store.Role{{Name: "builder", Cap: 3, Writes: true}})
		_, claim := postClaim(t, h, claimBody("builder"))
		tokens = append(tokens, claim.RunToken)
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET target_forge = 'forgejo', target_owner = 'acme', target_repo = 'shop'`); err != nil {
		t.Fatal(err)
	}
	if code, changes := postMessages(t, h, tokens[0], work.RunMessagesRequest{PlannedPaths: []string{"docs/api.md", "src/orders/"}}); code != http.StatusOK || len(changes) != 0 {
		t.Fatalf("the first writer is alone: %d %+v", code, changes)
	}
	_, second := postMessages(t, h, tokens[1], work.RunMessagesRequest{PlannedPaths: []string{"docs/api.md"}})
	if len(second) != 1 || second[0].Kind != work.BoardOverlap || second[0].Untrusted != "docs/api.md" {
		t.Fatalf("the second writer is told %+v", second)
	}
	if _, again := postMessages(t, h, tokens[1], work.RunMessagesRequest{Told: cites(second)}); len(again) != 0 {
		t.Errorf("told twice of the same files: %+v", again)
	}
	_, first := postMessages(t, h, tokens[0], work.RunMessagesRequest{})
	if len(first) != 1 || first[0].Untrusted != "docs/api.md" {
		t.Errorf("the first writer is told %+v", first)
	}
	_, wider := postMessages(t, h, tokens[1], work.RunMessagesRequest{PlannedPaths: []string{"docs/api.md", "src/orders/"}})
	if len(wider) != 1 || slices.Contains(cites(second), wider[0].Cite) {
		t.Errorf("a wider overlap is told as %+v", wider)
	}
}

// What one writer changed in a file that both change is shown to the other
// one, without a credential in it, and only as far as they share files.
func TestRunMessages_ShowWritersHowTheOtherChangedTheSameFile(t *testing.T) {
	s, _ := messagesServer(t, true)
	h, ctx := s.Handler(), context.Background()
	var tokens []string
	for _, name := range []string{"one", "two"} {
		shiftFixture(t, name, 10, []store.Role{{Name: "builder", Cap: 3, Writes: true}})
		_, claim := postClaim(t, h, claimBody("builder"))
		tokens = append(tokens, claim.RunToken)
	}
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET target_forge = 'forgejo', target_owner = 'acme', target_repo = 'shop'`); err != nil {
		t.Fatal(err)
	}
	send := func(run int, req work.RunMessagesRequest) work.RunMessagesResponse {
		t.Helper()
		code, resp := exchangeMessages(t, h, tokens[run], req)
		if code != http.StatusOK {
			t.Fatalf("messages answer %d", code)
		}
		return resp
	}
	if alone := send(0, work.RunMessagesRequest{PlannedPaths: []string{"shop/orders.py", "README.md", "docs/"}}); len(alone.EditsOf) != 0 {
		t.Fatalf("a writer that shares nothing is asked for %q", alone.EditsOf)
	}
	named := send(1, work.RunMessagesRequest{PlannedPaths: []string{"shop/orders.py", "docs/"}})
	if len(named.Changes) != 1 || !slices.Equal(named.EditsOf, []string{"shop/orders.py"}) {
		t.Fatalf("the second writer is answered %+v", named)
	}
	key := "ghp_" + strings.Repeat("a1B2", 9)
	send(0, work.RunMessagesRequest{Edits: []work.FileEdit{{Path: "shop/orders.py", Patch: "+FILE = 'orders.json'\n+KEY = '" + key + "'"}, {Path: "README.md", Patch: "+private to the first"}}})
	shown := send(1, work.RunMessagesRequest{Told: cites(named.Changes)})
	if len(shown.Changes) != 1 || len(shown.Changes[0].Edits) != 1 || shown.Changes[0].Edits[0].Path != "shop/orders.py" || !strings.HasPrefix(shown.Changes[0].Edits[0].Patch, "+FILE = 'orders.json'") {
		t.Fatalf("the second writer is shown %+v", shown.Changes)
	}
	if patch := shown.Changes[0].Edits[0].Patch; strings.Contains(patch, key) {
		t.Errorf("the second writer is shown a credential: %s", patch)
	}
	if again := send(1, work.RunMessagesRequest{Told: cites(shown.Changes)}); len(again.Changes) != 0 {
		t.Errorf("told twice of the same edit: %+v", again.Changes)
	}
	var kept string
	if err := testPool.QueryRow(ctx, `SELECT string_agg(changes::text, ' ') FROM run_board_catch_ups`).Scan(&kept); err != nil || !strings.Contains(kept, shown.Changes[0].Cite) || strings.Contains(kept, "orders.json") {
		t.Errorf("what the second writer was told is kept as %s, %v", kept, err)
	}
	send(0, work.RunMessagesRequest{Edits: []work.FileEdit{{Path: "shop/orders.py", Patch: "+FILE = 'orders.csv'"}}})
	if newer := send(1, work.RunMessagesRequest{}); len(newer.Changes) != 1 || !slices.Equal(newer.Changes[0].Edits, []work.FileEdit{{Path: "shop/orders.py", Patch: "+FILE = 'orders.csv'"}}) {
		t.Errorf("a newer edit is told as %+v", newer.Changes)
	}
	stored := func() (rows int) {
		t.Helper()
		if _, err := testStore.SweepFileEdits(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testPool.QueryRow(ctx, `SELECT count(*) FROM run_file_edits`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if rows := stored(); rows != 2 {
		t.Errorf("%d edits are kept while the Shift is open, want 2", rows)
	}
	send(0, work.RunMessagesRequest{Edits: []work.FileEdit{{Path: "shop/orders.py"}}})
	if undone := send(1, work.RunMessagesRequest{}); len(undone.Changes) != 0 {
		t.Errorf("an edit that was undone is told as %+v", undone.Changes)
	}
	if _, err := testPool.Exec(ctx, `UPDATE shifts SET closed_at = now()`); err != nil {
		t.Fatal(err)
	}
	if rows := stored(); rows != 0 {
		t.Errorf("%d edits are kept after the Shift closed", rows)
	}
}

// A writer that has changes and told nobody anything is asked once to say what
// the agents beside it need to know: in its Team, whatever their repository,
// and never when it is alone, spoke already or only works beside other
// versions of its own task.
func TestRunMessages_AskASilentWriterOnceToTellTheOthers(t *testing.T) {
	s, _ := messagesServer(t, true)
	h, ctx := s.Handler(), context.Background()
	writer := func(name string) (string, int64) {
		shiftID := shiftFixture(t, name, 10, []store.Role{{Name: "builder", Cap: 3, Writes: true}})
		_, claim := postClaim(t, h, claimBody("builder"))
		return claim.RunToken, workItemOfShift(t, shiftID)
	}
	changed := work.RunMessagesRequest{Changed: true}
	first, original := writer("one")
	if _, alone := postMessages(t, h, first, changed); len(alone) != 0 {
		t.Errorf("a writer that is alone is told %+v", alone)
	}
	second, item := writer("two")
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET version_of = $1 WHERE id = $2`, original, item); err != nil {
		t.Fatal(err)
	}
	if _, versions := postMessages(t, h, first, changed); len(versions) != 0 {
		t.Errorf("versions of one task hear of each other: %+v", versions)
	}
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET version_of = NULL, title = E'Say what an order\ncosts' WHERE id = $1`, item); err != nil {
		t.Fatal(err)
	}
	if _, unchanged := postMessages(t, h, first, work.RunMessagesRequest{}); len(unchanged) != 0 {
		t.Errorf("a writer without a change is told %+v", unchanged)
	}
	_, asked := postMessages(t, h, first, changed)
	if len(asked) != 1 || asked[0].Kind != work.BoardTellOthers || !strings.HasSuffix(asked[0].Untrusted, " Say what an order costs") || !strings.Contains(asked[0].Summary, work.OutboxFileEnv) {
		t.Fatalf("a writer with a change is told %+v", asked)
	}
	if _, again := postMessages(t, h, first, work.RunMessagesRequest{Changed: true, Told: cites(asked)}); len(again) != 0 {
		t.Errorf("asked twice: %+v", again)
	}
	if _, spoke := postMessages(t, h, second, work.RunMessagesRequest{Changed: true, Said: []work.RunMessage{{Key: "1", Text: "The file is JSON."}}}); len(spoke) != 0 {
		t.Errorf("a writer that spoke is asked: %+v", spoke)
	}
}

func TestRunMessages_AreOffUntilTheInstallationTurnsThemOn(t *testing.T) {
	s, operator := messagesServer(t, false)
	shiftID := shiftFixture(t, "quiet", 10, []store.Role{{Name: "analyst", Cap: 1}})
	h := s.Handler()
	_, claim := postClaim(t, h, claimBody("analyst"))
	if claim.LiveMessages {
		t.Error("the claim offers messages")
	}
	if code, _ := postMessages(t, h, claim.RunToken, work.RunMessagesRequest{}); code != http.StatusNotFound {
		t.Errorf("messages answer %d", code)
	}
	if live, said := operatorMessages(t, s, operator, workItemOfShift(t, shiftID)); live || said == nil {
		t.Errorf("live %v, messages %v", live, said)
	}
}

func TestRunMessages_FollowWhatTheTeamSaysBeforeTheInstallation(t *testing.T) {
	for _, talks := range []bool{true, false} {
		s, operator := messagesServer(t, !talks)
		s.TeamLiveMessages = map[string]bool{"bronze": talks, "copper": !talks}
		shiftID := shiftFixture(t, "own setting", 10, []store.Role{{Name: "analyst", Cap: 1}})
		h := s.Handler()
		_, claim := postClaim(t, h, claimBody("analyst"))
		if claim.LiveMessages != talks {
			t.Errorf("the Team says %v, the claim %v", talks, claim.LiveMessages)
		}
		want := http.StatusNotFound
		if talks {
			want = http.StatusOK
		}
		if code, _ := postMessages(t, h, claim.RunToken, work.RunMessagesRequest{}); code != want {
			t.Errorf("the Team says %v, messages answer %d", talks, code)
		}
		if live, _ := operatorMessages(t, s, operator, workItemOfShift(t, shiftID)); live != talks {
			t.Errorf("the Team says %v, the Work Item %v", talks, live)
		}
	}
}

func TestRunMessages_RefuseWhatNoWorkerSends(t *testing.T) {
	s, _ := messagesServer(t, true)
	shiftFixture(t, "bounds", 10, []store.Role{{Name: "analyst", Cap: 1}})
	h := s.Handler()
	_, claim := postClaim(t, h, claimBody("analyst"))
	for name, req := range map[string]work.RunMessagesRequest{
		"no key":          {Said: []work.RunMessage{{Text: "hello"}}},
		"no text":         {Said: []work.RunMessage{{Key: "1", Text: " "}}},
		"too many":        {Said: slices.Repeat([]work.RunMessage{{Key: "1", Text: "x"}}, work.MaxRunMessages+1)},
		"too many paths":  {PlannedPaths: make([]string, store.MaxPlannedPaths+1)},
		"too many edits":  {Edits: slices.Repeat([]work.FileEdit{{Path: "a", Patch: "x"}}, work.MaxFileEdits+1)},
		"no path":         {Edits: []work.FileEdit{{Patch: "x"}}},
		"an empty cite":   {Told: []string{""}},
		"an endless cite": {Told: []string{strings.Repeat("x", maxCiteLength+1)}},
	} {
		if code, _ := postMessages(t, h, claim.RunToken, req); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _ := postMessages(t, h, "unknown", work.RunMessagesRequest{}); code != http.StatusConflict && code != http.StatusNotFound && code != http.StatusGone {
		t.Errorf("an unknown Run: %d", code)
	}
}
