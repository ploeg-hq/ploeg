//go:build unix

package worker

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestLiveNotes_ANamedPipeInPlaceOfTheNotesFileDoesNotHoldTheWorker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.jsonl")
	api := &fakeNoteSender{}
	n, err := startLiveNotes(path, api, "run-1", testLeaks("s3cret-value"), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() {
		n.Close(context.Background())
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker still waits to read the agent's named pipe")
	}
	if got := api.keys(); len(got) != 0 {
		t.Fatalf("sent %v from a named pipe", got)
	}
}
