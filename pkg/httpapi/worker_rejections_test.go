package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

type rejectingServer struct {
	*Server
	log     *bytes.Buffer
	windows []func()
}

func newRejectingServer(t *testing.T) *rejectingServer {
	t.Helper()
	reset(t)
	security, err := NewWorkerSecurity(`[]`, strings.Repeat("s", 32), false)
	if err != nil {
		t.Fatal(err)
	}
	f := &rejectingServer{log: &bytes.Buffer{}}
	security.limited.after = func(_ time.Duration, end func()) { f.windows = append(f.windows, end) }
	f.Server = &Server{Log: slog.New(slog.NewTextHandler(f.log, nil)), Store: testStore, LeaseTTL: time.Minute, RoleCaps: plan.Plans{}, WorkerSecurity: security}
	return f
}

func (f *rejectingServer) guessFrom(address string) int {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/claim", strings.NewReader("{}"))
	r.RemoteAddr = address + ":40000"
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("x", 32))
	r.Header.Set("X-Ploeg-Worker-ID", "pod")
	w := httptest.NewRecorder()
	f.Handler().ServeHTTP(w, r)
	return w.Code
}

func recordedRejections(t *testing.T, source string) (n int) {
	t.Helper()
	if err := testPool.QueryRow(context.Background(), `
		SELECT COALESCE(sum(COALESCE((detail->>'suppressed')::int, 1)), 0) FROM audit_log
		WHERE action IN ('worker.request_rejected', 'worker.rejections_suppressed') AND detail->>'source' = $1`, source).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestEveryRejectedWorkerRequestIsCountedAndTheSuppressedOnesAreLoggedOnce(t *testing.T) {
	f := newRejectingServer(t)
	for i := range 100 {
		want := http.StatusUnauthorized
		if i >= workerRejectionLimit {
			want = http.StatusTooManyRequests
		}
		if got := f.guessFrom("10.0.0.7"); got != want {
			t.Fatalf("rejection %d answered %d, want %d", i+1, got, want)
		}
	}
	if len(f.windows) != 1 {
		t.Fatalf("%d windows opened, want 1", len(f.windows))
	}
	f.windows[0]()
	if n := recordedRejections(t, "10.0.0.7"); n != 100 {
		t.Errorf("the audit log accounts for %d rejections, want 100", n)
	}
	if n := strings.Count(f.log.String(), "suppressed=70"); n != 1 {
		t.Errorf("the log names the 70 suppressed rejections %d times, want once:\n%s", n, f.log)
	}
	if got := f.guessFrom("10.0.0.7"); got != http.StatusTooManyRequests || len(f.windows) != 2 {
		t.Errorf("a rejection within the minute answered %d with %d windows, want 429 in a new window", got, len(f.windows))
	}
}

func TestAnAddressPastItsLimitDoesNotSilenceAnother(t *testing.T) {
	f := newRejectingServer(t)
	for range workerRejectionLimit + 5 {
		f.guessFrom("10.0.0.7")
	}
	if got := f.guessFrom("10.0.0.8"); got != http.StatusUnauthorized {
		t.Errorf("another address answered %d, want 401", got)
	}
	if n := recordedRejections(t, "10.0.0.8"); n != 1 {
		t.Errorf("the audit log accounts for %d rejections of the other address, want 1", n)
	}
}

func TestManyAddressesTogetherDoNotFillTheAuditLog(t *testing.T) {
	f := newRejectingServer(t)
	if _, err := testPool.Exec(context.Background(), `
		INSERT INTO audit_log(actor, action, detail)
		SELECT 'ploegd:auth', 'worker.request_rejected', jsonb_build_object('source', 'fixture-' || g) FROM generate_series(1, $1) g`,
		workerRejectionTotalLimit); err != nil {
		t.Fatal(err)
	}
	if got := f.guessFrom("10.0.0.9"); got != http.StatusTooManyRequests {
		t.Fatalf("an address past the total answered %d, want 429", got)
	}
	f.windows[0]()
	if n := recordedRejections(t, "10.0.0.9"); n != 1 {
		t.Errorf("the audit log accounts for %d rejections past the total, want 1", n)
	}
}

func TestLimitedSourcesKeepsABoundedNumberOfAddresses(t *testing.T) {
	var ends []func()
	l := &limitedSources{after: func(_ time.Duration, end func()) { ends = append(ends, end) }}
	reported := map[string]int{}
	report := func(source string, n int) { reported[source] = n }
	for i := range limitedSourcesKept + 50 {
		l.limit(fmt.Sprintf("address-%d", i), time.Minute, report)
	}
	for _, end := range ends {
		end()
	}
	if len(reported) != limitedSourcesKept+1 || reported[otherSources] != 50 {
		t.Errorf("%d addresses reported, %d under %q; want %d and 50", len(reported), reported[otherSources], otherSources, limitedSourcesKept+1)
	}
	if len(l.suppressed) != 0 {
		t.Errorf("%d addresses are still counted after every window ended", len(l.suppressed))
	}
}

func TestAnInternalErrorNamesOnlyItsRequest(t *testing.T) {
	dsn := fmt.Sprintf("postgresql://postgres:postgres@localhost:%d/postgres?sslmode=disable", testPort)
	broken, err := store.New(context.Background(), dsn, store.PoolConfig{})
	if err != nil {
		t.Fatal(err)
	}
	broken.Close()
	var log bytes.Buffer
	s := &Server{Log: slog.New(slog.NewTextHandler(&log, nil)), Store: broken, LeaseTTL: time.Minute, ForgeCreds: mintingBroker{},
		WorkerSecurity: &WorkerSecurity{AllowLegacy: true}}
	for _, route := range []struct{ path, body string }{
		{"/api/v1/runs/run-1/renew", ""},
		{"/api/v1/runs/run-1/checkpoint", `{"phase":"working"}`},
		{"/api/v1/runs/run-1/outcome", `{"outcome":"no_change_needed","summary":"nothing to do"}`},
		{"/api/v1/runs/run-1/forge-credential", ""},
	} {
		t.Run(route.path, func(t *testing.T) {
			log.Reset()
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.body)))
			body := strings.TrimSpace(w.Body.String())
			if w.Code != http.StatusInternalServerError || strings.Contains(body, "pool") {
				t.Fatalf("answered %d %q, want 500 without the store's error", w.Code, body)
			}
			id := body[strings.LastIndex(body, " ")+1:]
			if len(id) != 12 || !strings.Contains(log.String(), "request_id="+id) || !strings.Contains(log.String(), "closed pool") {
				t.Errorf("the log does not hold the cause under the id %q of the answer:\n%s", id, log.String())
			}
		})
	}
}

func TestTheLogSaysWhyAWorkerIsRejectedAndTheWorkerIsNotTold(t *testing.T) {
	s, bootstrap := secureWorkerFixture(t, &managedBrokerFixture{})
	log := &bytes.Buffer{}
	s.Log = slog.New(slog.NewTextHandler(log, nil))
	claim := func(team string) string { return `{"team":"` + team + `","role":"reviewer","harness":"openhands"}` }
	for name, c := range map[string]struct {
		path, token, worker, body string
		why                       workerRefusal
	}{
		"no token":           {"/api/v1/claim", "", "pod", claim("bronze"), refusedWithoutToken},
		"a token added late": {"/api/v1/claim", strings.Repeat("n", 32), "pod", claim("bronze"), refusedUnknownToken},
		"another Team":       {"/api/v1/claim", bootstrap, "pod", claim("silver"), refusedOtherScope},
		"no worker id":       {"/api/v1/claim", bootstrap, "", claim("bronze"), refusedMalformed},
		"an unknown Run":     {"/api/v1/runs/none/heartbeat", bootstrap, "pod", "{}", refusedUnknownRun},
	} {
		log.Reset()
		answer := workerRequest(s, http.MethodPost, c.path, c.token, c.worker, c.body)
		if answer.Code != http.StatusUnauthorized || strings.TrimSpace(answer.Body.String()) != "worker request unauthorized" {
			t.Errorf("%s: answered %d %q", name, answer.Code, answer.Body.String())
		}
		if !strings.Contains(log.String(), string(c.why)) {
			t.Errorf("%s: the log says %q, want %q", name, log.String(), c.why)
		}
	}
}
