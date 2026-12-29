package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type fakeMessages struct {
	mu      sync.Mutex
	asked   []work.RunMessagesRequest
	changes []work.BoardChange
	editsOf []string
	err     error
}

type fakeCheckout struct {
	touched []string
	edits   map[string]string
	broken  error
}

func (c *fakeCheckout) files(context.Context) ([]string, error) { return c.touched, c.broken }

func (c *fakeCheckout) patches(_ context.Context, files []string) ([]work.FileEdit, error) {
	out := make([]work.FileEdit, 0, len(files))
	for _, file := range files {
		out = append(out, work.FileEdit{Path: file, Patch: c.edits[file]})
	}
	return out, c.broken
}

func (f *fakeMessages) Messages(_ context.Context, _ string, req work.RunMessagesRequest) (work.RunMessagesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, req)
	return work.RunMessagesResponse{Changes: f.changes, EditsOf: f.editsOf}, f.err
}

func (f *fakeMessages) last(t *testing.T) work.RunMessagesRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.asked) == 0 {
		t.Fatal("ploegd was asked nothing")
	}
	return f.asked[len(f.asked)-1]
}

func startTestMessages(t *testing.T, api *fakeMessages, board *fakeBoard) (*liveMessages, *boardWatch, string) {
	t.Helper()
	dir := t.TempDir()
	watch, err := startBoardWatch(filepath.Join(dir, "board.md"), board, "run-1", nil, discardLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watch.Close)
	path := filepath.Join(dir, "outbox.jsonl")
	m, err := newLiveMessages(path, api, "run-1", watch, testLeaks("ghp_supersecret"), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	return m, watch, path
}

var (
	noteLeft = work.BoardChange{Source: work.SourcePloeg, Kind: work.BoardOperatorNote, Cite: "operator note 7",
		Summary: "A person (alice) left an instruction.", Untrusted: "The endpoint is POST /orders."}
	filesShared = work.BoardChange{Source: work.SourcePloeg, Kind: work.BoardOverlap, Cite: "shared files with VIK-40 ab12cd34",
		Summary: "VIK-40 changes files you do too.", Untrusted: "docs/api.md"}
)

// What the agent says and plans reaches ploegd once, resent only when ploegd
// did not take it, and a line with a credential or without a message never
// leaves the sandbox.
func TestLiveMessages_SendsWhatTheAgentSaysAndPlans(t *testing.T) {
	api := &fakeMessages{}
	m, _, path := startTestMessages(t, api, &fakeBoard{})
	appendLine(t, path, `{"plan":["./src/orders/","docs/api.md","/etc/passwd","../other"," "]}`+"\n")
	appendLine(t, path, `{"to":" #41 ","text":"The endpoint is POST /orders."}`+"\n"+`{"to":"#41"}`+"\nnot json\n"+`{"text":"token ghp_\u0073upersecret"}`+"\n"+`{"text":"half`)
	api.err = errors.New("ploegd restarting")
	m.exchange(context.Background())
	api.err = nil
	m.exchange(context.Background())
	for _, req := range api.asked {
		if want := []string{"src/orders/", "docs/api.md"}; !slices.Equal(req.PlannedPaths, want) {
			t.Errorf("planned %v, want %v", req.PlannedPaths, want)
		}
		if len(req.Said) != 1 || req.Said[0] != (work.RunMessage{Key: "2", To: "#41", Text: "The endpoint is POST /orders."}) {
			t.Errorf("said %+v", req.Said)
		}
	}
	m.exchange(context.Background())
	if again := api.last(t); len(again.Said) != 0 || again.PlannedPaths != nil {
		t.Errorf("sent again what ploegd already has: %+v", again)
	}
	for range work.MaxRunMessages + 3 {
		appendLine(t, path, `{"text":"again"}`+"\n")
	}
	m.exchange(context.Background())
	if got := len(api.last(t).Said); got != work.MaxRunMessages-1 {
		t.Errorf("sent %d more messages, want %d: the half line was not one", got, work.MaxRunMessages-1)
	}
}

// A change reaches the adapter's inbox and the board file once; ploegd hears
// that the agent was told, and what it was not told is in the prompt it gets
// before it finishes.
func TestLiveMessages_TellsTheAgentWhileItWorksOrBeforeItFinishes(t *testing.T) {
	api := &fakeMessages{changes: []work.BoardChange{noteLeft, filesShared}}
	board := &fakeBoard{}
	m, watch, _ := startTestMessages(t, api, board)
	m.exchange(context.Background())
	m.exchange(context.Background())
	if raw, _ := os.ReadFile(watch.path); !strings.Contains(string(raw), "[ploeg, operator note 7]") || !strings.Contains(string(raw), "[ploeg, shared files with VIK-40 ab12cd34]") {
		t.Errorf("the board file does not hold what waits for the agent:\n%s", raw)
	}
	message, ok := m.Inbox().Take()
	if !ok || message.ID != noteLeft.Cite || !strings.Contains(message.Text, "The endpoint is POST /orders.") || !strings.Contains(message.Text, "An operator note is different") {
		t.Fatalf("the first message is %+v", message)
	}
	m.Inbox().Told(message)
	board.changes = nil
	m.beforeFinish(context.Background())
	if got := api.last(t).Told; !slices.Equal(got, []string{noteLeft.Cite}) {
		t.Errorf("ploegd heard that the agent was told %v", got)
	}
	prompt := watch.catchUp(context.Background())
	if !strings.Contains(prompt, "docs/api.md") || strings.Contains(prompt, "POST /orders") {
		t.Errorf("before it finishes the agent reads only what it was not told:\n%s", prompt)
	}
	if left := m.Inbox().Drain(); len(left) != 0 {
		t.Errorf("the agent would be told again: %+v", left)
	}
}

// Others hear which files a Run changes also when its agent does not say so: a
// small model often forgets to.
func TestLiveMessages_CountsWhatTheAgentChangedAsItsPlan(t *testing.T) {
	api := &fakeMessages{}
	m, _, path := startTestMessages(t, api, &fakeBoard{})
	checkout := &fakeCheckout{}
	m.watchCheckout(checkout)
	look := func() work.RunMessagesRequest {
		m.looked = time.Time{}
		m.exchange(context.Background())
		return api.last(t)
	}
	if first := look(); first.Changed || first.PlannedPaths != nil {
		t.Errorf("an unchanged checkout is sent as %+v", first)
	}
	checkout.touched = []string{"shop/orders.py"}
	if edited := look(); !edited.Changed || !slices.Equal(edited.PlannedPaths, checkout.touched) {
		t.Errorf("a changed file is sent as %+v", edited)
	}
	if again := look(); !again.Changed || again.PlannedPaths != nil {
		t.Errorf("the same file is sent again: %+v", again)
	}
	appendLine(t, path, `{"plan":["shop/","README.md"]}`+"\n")
	checkout.touched = []string{"shop/orders.py", "tests/test_orders.py"}
	if both := look(); !slices.Equal(both.PlannedPaths, []string{"shop/", "README.md", "tests/test_orders.py"}) {
		t.Errorf("a plan and changes are sent as %v", both.PlannedPaths)
	}
	checkout.touched = []string{"notes-ghp_supersecret.txt"}
	if leaking := look(); leaking.PlannedPaths != nil {
		t.Errorf("a file name with a credential left the sandbox: %v", leaking.PlannedPaths)
	}
	checkout.broken = errors.New("no HEAD yet")
	if unread := look(); unread.PlannedPaths != nil {
		t.Errorf("a checkout that cannot be read takes the plan back: %v", unread.PlannedPaths)
	}
}

// The agent of another Run is shown a file as this Run changed it: once
// ploegd says that both change it, again when enough time passed for a newer
// version to be worth reading, and never with a credential.
func TestLiveMessages_ShowTheEditsAnotherRunHasToKnow(t *testing.T) {
	api := &fakeMessages{editsOf: []string{"shop/orders.py", "shop/total.py"}}
	m, _, _ := startTestMessages(t, api, &fakeBoard{})
	checkout := &fakeCheckout{touched: []string{"README.md", "shop/orders.py"}, edits: map[string]string{"README.md": "+a shop", "shop/orders.py": "+one"}}
	m.watchCheckout(checkout)
	look := func() []work.FileEdit {
		m.looked = time.Time{}
		m.exchange(context.Background())
		return api.last(t).Edits
	}
	if asked := look(); len(asked) != 0 {
		t.Fatalf("edits nobody asked for are sent: %+v", asked)
	}
	api.err = errors.New("ploegd restarts")
	_ = look()
	api.err = nil
	if shown := look(); !slices.Equal(shown, []work.FileEdit{{Path: "shop/orders.py", Patch: "+one"}}) {
		t.Fatalf("the shared file is sent as %+v", shown)
	}
	checkout.edits["shop/orders.py"] = "+two"
	if soon := look(); len(soon) != 0 {
		t.Errorf("a newer edit is sent at once: %+v", soon)
	}
	m.shownAt = time.Now().Add(-editsRefresh)
	if later := look(); !slices.Equal(later, []work.FileEdit{{Path: "shop/orders.py", Patch: "+two"}}) {
		t.Errorf("a newer edit is sent later as %+v", later)
	}
	checkout.edits["shop/orders.py"] = "+key = ghp_supersecret"
	m.shownAt = time.Now().Add(-editsRefresh)
	if leaking := look(); !slices.Equal(leaking, []work.FileEdit{{Path: "shop/orders.py"}}) {
		t.Errorf("an edit with a credential is sent as %+v", leaking)
	}
	api.editsOf, checkout.touched = nil, nil
	for i := range work.MaxFileEdits + 2 {
		file := fmt.Sprintf("many/%d.py", i)
		api.editsOf, checkout.touched = append(api.editsOf, file), append(checkout.touched, file)
		checkout.edits[file] = "+x"
	}
	_ = look()
	if many := look(); len(many) != work.MaxFileEdits {
		t.Errorf("%d files are shown, want %d", len(many), work.MaxFileEdits)
	}
}

func TestLiveMessages_StopWhenPloegdCarriesNoneOrTheRunLeaked(t *testing.T) {
	api := &fakeMessages{err: errMessagesOff}
	m, _, _ := startTestMessages(t, api, &fakeBoard{})
	m.exchange(context.Background())
	m.exchange(context.Background())
	if len(api.asked) != 1 {
		t.Errorf("asked %d times after ploegd said it carries none", len(api.asked))
	}
	leaked := &fakeMessages{}
	m, _, path := startTestMessages(t, leaked, &fakeBoard{})
	appendLine(t, path, `{"text":"hello"}`+"\n")
	m.leaks.watch.record(credentialLeak{kind: credentialForgeToken})
	m.exchange(context.Background())
	if len(leaked.asked) != 0 {
		t.Error("a Run that leaked a credential still sent a message")
	}
	var none *liveMessages
	none.start(nil)
	none.beforeFinish(context.Background())
	none.Close(context.Background())
	if none.Inbox() != (*harness.Inbox)(nil) {
		t.Error("a Run without messages has an inbox")
	}
}

// What the agent says in its last step still leaves after it stopped.
func TestLiveMessages_CloseSendsTheLastLine(t *testing.T) {
	api := &fakeMessages{}
	m, _, path := startTestMessages(t, api, &fakeBoard{})
	m.start(nil)
	appendLine(t, path, `{"text":"The build needs Go 1.26."}`+"\n")
	m.Close(context.Background())
	if said := api.last(t).Said; len(said) != 1 {
		t.Errorf("said %+v", said)
	}
}

func TestMessagesSection_AsksOnlyAWriterForItsPlan(t *testing.T) {
	writer, reader := messagesSection(true), messagesSection(false)
	if !strings.Contains(writer, `'{"plan":["src/orders/","docs/api.md"]}' >> "$PLOEG_OUTBOX_FILE"`) || strings.Contains(reader, `"plan"`) {
		t.Errorf("writer:\n%s\nreader:\n%s", writer, reader)
	}
	for _, section := range []string{writer, reader} {
		if !strings.Contains(section, "It\napproves nothing") || strings.Contains(section, "%!") {
			t.Errorf("section:\n%s", section)
		}
	}
}
