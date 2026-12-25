package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestARunCancelledUnderItsWorkerIsNamedAsEnded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/claim":
			_ = json.NewEncoder(w).Encode(ClaimResponse{RunToken: "rt", Deadline: time.Now().Add(time.Minute),
				WorkItem: work.WorkItem{ID: "1", ExternalID: "7", Title: "t"}, Role: "reviewer", PreAuthor: true})
		case strings.HasSuffix(r.URL.Path, "/outcome"):
			http.Error(w, "no such run", http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := Config{Team: "bronze", Role: "reviewer", WorkDir: t.TempDir(), APIURL: srv.URL,
		ForgeURL: gitForge(t, map[string]string{"README.md": "# example\n"}), DefaultForge: harness.ForgeForgejo,
		BuilderToken: "tok", ForgeTokenAccess: ForgeTokenReadOnly, RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development"}
	err := New(cfg, &identifyingAdapter{}, llmbroker.Static{Key: "sk-test"}, discardLog()).RunContext(context.Background())
	if !errors.Is(err, ErrRunEnded) {
		t.Fatalf("RunContext() = %v, want ErrRunEnded: a person cancelled the Run, the worker did not fail", err)
	}
}

func shortClaimWaits(t *testing.T, waits ...time.Duration) {
	t.Helper()
	original := claimWaits
	claimWaits = waits
	t.Cleanup(func() { claimWaits = original })
}

func TestAWorkerThatStartsDuringAnUpgradeWaitsForPloegd(t *testing.T) {
	shortClaimWaits(t, 50*time.Millisecond, 100*time.Millisecond, 200*time.Millisecond, 400*time.Millisecond, 800*time.Millisecond)
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reserved.Addr().String()
	_ = reserved.Close()
	claims := make(chan struct{}, 10)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		claims <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	})}
	t.Cleanup(func() { _ = srv.Close() })
	time.AfterFunc(120*time.Millisecond, func() {
		if listener, err := net.Listen("tcp", address); err == nil {
			_ = srv.Serve(listener)
		}
	})
	if err := New(Config{Team: "bronze", APIURL: "http://" + address}, nil, nil, discardLog()).RunContext(context.Background()); err != nil {
		t.Fatalf("RunContext() = %v, want an empty-handed exit once ploegd is back", err)
	}
	if len(claims) != 1 {
		t.Errorf("ploegd got %d claims, want 1", len(claims))
	}
}

func TestAClaimPloegdMayHaveTakenIsNotSentTwice(t *testing.T) {
	shortClaimWaits(t, time.Millisecond, time.Millisecond)
	claims := make(chan struct{}, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		claims <- struct{}{}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	if err := New(Config{Team: "bronze", APIURL: srv.URL}, nil, nil, discardLog()).RunContext(context.Background()); err == nil {
		t.Fatal("RunContext() = nil, want an error: the answer to the claim was lost")
	}
	if len(claims) != 1 {
		t.Errorf("ploegd got %d claims, want 1: it may have given the work out already", len(claims))
	}
}

func TestAWorkerGivesUpWhenPloegdStaysAway(t *testing.T) {
	shortClaimWaits(t, time.Millisecond, time.Millisecond)
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	if err := New(Config{Team: "bronze", APIURL: srv.URL}, nil, nil, discardLog()).RunContext(context.Background()); !errors.Is(err, errPloegdAway) {
		t.Fatalf("RunContext() = %v, want errPloegdAway, so that the Job fails and somebody looks", err)
	}
}
