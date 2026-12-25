package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestARenewalThatMeetsTheAcceptedOutcomeIsNoLostLease(t *testing.T) {
	forge := newWriterForge(t, false, pullsNone)
	log := &lockedLog{}
	ticks := make(chan time.Time)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/claim"):
			_ = json.NewEncoder(w).Encode(ClaimResponse{RunToken: "rt", Role: "reviewer", WorkItem: work.WorkItem{ID: "1", ExternalID: "7", Title: "t"}})
		case strings.HasSuffix(r.URL.Path, "/renew"):
			w.WriteHeader(http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/outcome"):
			ticks <- time.Now()
			for deadline := time.Now().Add(5 * time.Second); !strings.Contains(log.String(), "lease") && time.Now().Before(deadline); {
				time.Sleep(5 * time.Millisecond)
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(api.Close)
	w := New(Config{APIURL: api.URL, ForgeURL: forge.url, DefaultForge: harness.ForgeForgejo, BuilderToken: "tok",
		RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development", WorkDir: t.TempDir(), Role: "reviewer"},
		&rebasingAgent{t: t, script: "true"}, llmbroker.Static{}, slog.New(slog.NewTextHandler(log, nil)))
	w.RenewTicks = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }

	if err := w.RunContext(context.Background()); err != nil {
		t.Fatal(err)
	}

	said := log.String()
	if strings.Contains(said, "level=ERROR") || !strings.Contains(said, "the reported outcome released the lease") {
		t.Errorf("a Run that ended well logs\n%s", said)
	}
}
