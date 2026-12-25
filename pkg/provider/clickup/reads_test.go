package clickup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func TestOneActionReadsATaskOnceUntilPloegWrites(t *testing.T) {
	var reads atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			return
		}
		if r.URL.Path == "/task/t1" {
			reads.Add(1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "t1", "name": "Opening hours", "list": map[string]string{"id": "901"}})
	}))
	defer srv.Close()
	p := &Provider{Token: "tok", BaseURL: srv.URL}
	act := func(ctx context.Context) {
		t.Helper()
		if _, err := p.FetchItem(ctx, "t1"); err != nil {
			t.Fatal(err)
		}
		if scope, err := p.Scope(ctx, "t1"); err != nil || scope.ID != "901" {
			t.Fatalf("scope = %+v, %v", scope, err)
		}
		if _, err := p.Parents(ctx, "t1"); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Dependencies(ctx, "t1"); err != nil {
			t.Fatal(err)
		}
	}

	act(context.Background())
	if n := reads.Swap(0); n != 4 {
		t.Errorf("without one action around them, four steps read the task %d times, want 4", n)
	}
	ctx := provider.OneRead(context.Background())
	act(ctx)
	if n := reads.Swap(0); n != 1 {
		t.Errorf("within one action the task was read %d times, want 1", n)
	}
	if err := p.Comment(ctx, "t1", "Started."); err != nil {
		t.Fatal(err)
	}
	act(ctx)
	if n := reads.Swap(0); n != 1 {
		t.Errorf("after Ploeg wrote, the task was read %d times, want 1 fresh read", n)
	}
	act(provider.OneRead(context.Background()))
	if n := reads.Load(); n != 1 {
		t.Errorf("another action read the task %d times, want its own read", n)
	}
}
