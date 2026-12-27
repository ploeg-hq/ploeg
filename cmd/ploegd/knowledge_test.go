package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/httpapi"
	"github.com/ploeg-hq/ploeg/pkg/knowledgegraph"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// The first pass of the note loop serves notes an earlier graph held as well
// as those still waiting.
func TestNoteWriteLoop_TakesOverAndSettlesOnItsFirstPass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: "note-loop", Team: "bronze", Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	for key, written := range map[string]any{"held-by-the-graph": time.Now(), "still-waiting": nil} {
		if _, err := testPool.Exec(ctx, `INSERT INTO work_item_note_outbox
			(note_key, work_item_id, root_work_item_id, repository, learning, suggested_scope, written_by,
			 author_kind, author, trust, written_at)
			VALUES ($1, $2, $2, '', jsonb_build_object('type', 'Fact', 'title', $1::text, 'body', 'b'), 'work-item',
			 'person:ada', 'person', 'ada', 'trusted', $3)`, key, id, written); err != nil {
			t.Fatal(err)
		}
	}
	book := store.Notebook{Store: testStore}
	server := &httpapi.Server{Store: testStore, Log: slog.New(slog.DiscardHandler), Notes: book}
	done := make(chan struct{})
	go func() { defer close(done); noteWriteLoop(ctx, server, time.Hour) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		found, _, err := book.ScopeNotes(ctx, id, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(found) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the first pass settled %d of 2 notes", len(found))
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestNoteHome_NotesHaveOneHome(t *testing.T) {
	st, graph := &store.Store{}, &knowledgegraph.Notes{Graph: "acme-notes"}
	if home, err := noteHome(st, nil); home != nil || err != nil {
		t.Errorf("without settings notes live in %T (%v), want nowhere", home, err)
	}
	if home, err := noteHome(st, graph); home != graph || err != nil {
		t.Errorf("with a graph notes live in %T (%v)", home, err)
	}
	t.Setenv("PLOEG_NOTES", "on")
	if home, err := noteHome(st, nil); home != (store.Notebook{Store: st}) || err != nil {
		t.Errorf("with PLOEG_NOTES=on notes live in %T (%v)", home, err)
	}
	if _, err := noteHome(st, graph); err == nil {
		t.Error("two homes for notes were accepted")
	}
	t.Setenv("PLOEG_NOTES", "maybe")
	if _, err := noteHome(st, nil); err == nil {
		t.Error("PLOEG_NOTES=maybe was accepted")
	}
}
