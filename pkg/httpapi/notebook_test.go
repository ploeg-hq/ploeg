package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/notes"
	"github.com/ploeg-hq/ploeg/pkg/omnigraph/omnigraphtest"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

func notebookServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	s := &Server{
		Store:          testStore,
		LeaseTTL:       time.Minute,
		Log:            slog.New(slog.DiscardHandler),
		WorkerSecurity: &WorkerSecurity{AllowLegacy: true},
		Notes:          store.Notebook{Store: testStore},
	}
	return s, s.Handler()
}

func readsUnder(t *testing.T, h http.Handler, task string, root int64) harness.KnowledgeNotes {
	t.Helper()
	id := ingestFor(t, task, "bronze")
	if root != 0 {
		setRoot(t, id, root)
	}
	_, resp := runKnowledgeGET(t, h, claimLegacy(t, h, "bronze").RunToken, "")
	if resp.Notes.Status != harness.KnowledgeOK {
		t.Fatalf("notes are %q", resp.Notes.Status)
	}
	return resp.Notes
}

// Without a graph server, a Run's note reaches later Runs of its root from
// Ploeg's own database, and no Run of other work (ADR-0212).
func TestNotebook_ANoteReachesLaterRunsOfTheSameRootOnly(t *testing.T) {
	reset(t)
	s, h := notebookServer(t)
	root := ingestFor(t, "9500", "bronze")
	reportLearnings(t, h, claimLegacy(t, h, "bronze").RunToken, pitfall)
	before := readsUnder(t, h, "9501", root)
	s.SweepNoteWrites(context.Background())
	after := readsUnder(t, h, "9502", root)
	if len(before.Items) != 0 || len(after.Items) != 1 || after.Items[0].Body != pitfall.Body || after.Items[0].Trust != "untrusted" {
		t.Fatalf("before %+v after %+v", before.Items, after.Items)
	}
	if before.Commit == after.Commit || after.Commit == "" {
		t.Errorf("revisions %q and %q", before.Commit, after.Commit)
	}
	if other := readsUnder(t, h, "9503", 0); len(other.Items) != 0 {
		t.Errorf("a Run under another root read %+v", other.Items)
	}
}

// Disagreeing notes are flagged, and an informed Run's note replaces the one
// it was briefed with, as in the notes graph.
func TestNotebook_FlagsADisagreementAndSupersedesWhenInformed(t *testing.T) {
	reset(t)
	s, h := notebookServer(t)
	ctx := context.Background()
	learned := func(body string) harness.Learning {
		return harness.Learning{Type: "Pitfall", Title: "Tests need the database", Body: body}
	}
	root := ingestFor(t, "9510", "bronze")
	setRoot(t, ingestFor(t, "9511", "bronze"), root)
	first, concurrent := claimLegacy(t, h, "bronze"), claimLegacy(t, h, "bronze")
	reportLearnings(t, h, first.RunToken, learned("Start postgres first."))
	s.SweepNoteWrites(ctx)
	reportLearnings(t, h, concurrent.RunToken, learned("Use sqlite."))
	s.SweepNoteWrites(ctx)
	reviews, err := testStore.NoteReviews(ctx, nil, false, 10)
	if err != nil || len(reviews) != 1 || reviews[0].Kind != "contradiction" {
		t.Fatalf("reviews %+v %v", reviews, err)
	}
	if got := readsUnder(t, h, "9512", root); len(got.Items) != 2 || !got.Items[0].Contested || !got.Items[1].Contested {
		t.Fatalf("contested notes read as %+v", got.Items)
	}
	if _, err := testStore.DecideNoteReview(ctx, reviews[0].ID, store.DecisionKeepNewer, "ryan", "CI uses it", nil); err != nil {
		t.Fatal(err)
	}
	s.SweepNoteWrites(ctx)
	if got := readsUnder(t, h, "9513", root); len(got.Items) != 1 || got.Items[0].Body != "Use sqlite." || got.Items[0].Contested {
		t.Fatalf("after the decision %+v", got.Items)
	}
	setRoot(t, ingestFor(t, "9514", "bronze"), root)
	reportLearnings(t, h, claimLegacy(t, h, "bronze").RunToken, learned("Use sqlite 3.46 or newer."))
	s.SweepNoteWrites(ctx)
	if got := readsUnder(t, h, "9515", root); len(got.Items) != 1 || got.Items[0].Body != "Use sqlite 3.46 or newer." {
		t.Fatalf("an informed update left %+v", got.Items)
	}
}

// A merge promotes a repository note, and other work on the repository reads
// it; work on another repository does not.
func TestNotebook_AMergedPullRequestSharesTheNoteWithTheRepository(t *testing.T) {
	reset(t)
	s, h := notebookServer(t)
	ctx := context.Background()
	id := ingestFor(t, "9520", "bronze")
	setRepository(t, id, "acme", "shop")
	reportLearnings(t, h, claimLegacy(t, h, "bronze").RunToken,
		harness.Learning{Type: "Convention", Title: "Migrations are append-only", Body: "Add the next file.", Scope: "repository"})
	if err := testStore.ReviewOutcomeNote(ctx, id, 12, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.SweepNoteWrites(ctx)
	for repo, want := range map[string]int{"shop": 2, "other": 0} {
		reader := ingestFor(t, "9521-"+repo, "bronze")
		setRepository(t, reader, "acme", repo)
		_, resp := runKnowledgeGET(t, h, claimLegacy(t, h, "bronze").RunToken, "")
		if len(resp.Notes.Items) != want {
			t.Errorf("work on %s read %v", repo, noteKeys(resp.Notes.Items))
		}
	}
}

// A write decided on an older read of the subject is refused, and a repeated
// write changes nothing.
func TestNotebook_RefusesAWriteDecidedOnAnOlderRead(t *testing.T) {
	reset(t)
	_, h := notebookServer(t)
	ctx := context.Background()
	ingestFor(t, "9530", "bronze")
	reportLearnings(t, h, claimLegacy(t, h, "bronze").RunToken, pitfall)
	ingestFor(t, "9531", "bronze")
	reportLearnings(t, h, claimLegacy(t, h, "bronze").RunToken, pitfall)
	due, err := testStore.ClaimNoteWrites(ctx, 10, time.Minute)
	if err != nil || len(due) != 2 {
		t.Fatalf("due %d %v", len(due), err)
	}
	book := store.Notebook{Store: testStore}
	_, stale, err := book.SubjectNotes(ctx, due[0].Note().Subject)
	if err != nil {
		t.Fatal(err)
	}
	written, err := book.Write(ctx, due[0].Note(), notes.Decision{}, stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := book.Write(ctx, due[1].Note(), notes.Decision{}, stale); !errors.Is(err, notes.ErrMoved) {
		t.Errorf("a stale write answered %v", err)
	}
	if again, err := book.Write(ctx, due[0].Note(), notes.Decision{}, written); err != nil || again != written {
		t.Errorf("a repeated write answered %q %v, want %q", again, err, written)
	}
}

// Notes an Omnigraph graph already holds read the same after ploegd moves to
// its own database: what was replaced or retracted stays history.
func TestNotebook_TakesOverTheNotesOfAnEarlierGraph(t *testing.T) {
	reset(t)
	graph := omnigraphtest.NewNotes(t)
	old := workItemNotesServer(t, graph)
	oldHandler := old.Handler()
	ctx := context.Background()
	learned := func(body string) harness.Learning {
		return harness.Learning{Type: "Pitfall", Title: "Tests need the database", Body: body}
	}
	root := ingestFor(t, "9540", "bronze")
	reportLearnings(t, oldHandler, claimLegacy(t, oldHandler, "bronze").RunToken, learned("Start postgres first."))
	old.SweepNoteWrites(ctx)
	setRoot(t, ingestFor(t, "9541", "bronze"), root)
	reportLearnings(t, oldHandler, claimLegacy(t, oldHandler, "bronze").RunToken, learned("Use sqlite."))
	old.SweepNoteWrites(ctx)
	fromGraph := readsUnder(t, oldHandler, "9542", root)

	s, h := notebookServer(t)
	book := s.Notes.(store.Notebook)
	if settled, skipped, err := book.TakeOver(ctx); settled != 2 || skipped != 0 || err != nil {
		t.Fatalf("took over %d, skipped %d: %v", settled, skipped, err)
	}
	if settled, _, err := book.TakeOver(ctx); settled != 0 || err != nil {
		t.Errorf("a second pass took over %d: %v", settled, err)
	}
	s.SweepNoteWrites(ctx)
	fromDatabase := readsUnder(t, h, "9543", root)
	if len(fromGraph.Items) != 1 || len(fromDatabase.Items) != 1 || fromDatabase.Items[0].Key != fromGraph.Items[0].Key ||
		fromDatabase.Items[0].Body != "Use sqlite." {
		t.Fatalf("graph served %+v, database %+v", fromGraph.Items, fromDatabase.Items)
	}
	if reviews, err := testStore.NoteReviews(ctx, nil, true, 10); err != nil || len(reviews) != 0 {
		t.Errorf("taking over opened reviews %+v %v", reviews, err)
	}
}
