package worker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func assertInfraFailure(t *testing.T, report harness.OutcomeReport, reason work.FailureReason, summary string) {
	t.Helper()
	if report.Outcome != work.OutcomeFailed || report.FailureReason != string(reason) || report.StuckReason != "" ||
		!strings.Contains(report.Summary, summary) {
		t.Errorf("report = %+v, want failed/%s mentioning %q", report, reason, summary)
	}
}

func TestACloneTheForgeDidNotAnswerIsAnInfraFailure(t *testing.T) {
	broken := newReviewForge(t, false)
	broken.set(forgeBroken)
	refused := httptest.NewServer(http.NotFoundHandler())
	refused.Close()
	throttled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	t.Cleanup(throttled.Close)

	for name, url := range map[string]string{"server error": broken.url, "connection refused": refused.URL, "throttled": throttled.URL} {
		t.Run(name, func(t *testing.T) {
			report := cloneOnly(t, url)
			assertInfraFailure(t, report, work.FailureInfraNode, "the forge did not answer: fatal: ")
		})
	}
}

func shortCredentialRefusalWaits(t *testing.T) {
	t.Helper()
	original := credentialRefusalWaits
	credentialRefusalWaits = []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond}
	t.Cleanup(func() { credentialRefusalWaits = original })
}

// refusingForge answers the first refusals requests with status and passes every
// later one on to a forge that serves the repository.
func refusingForge(t *testing.T, status int, refusals int32) (forgeURL string, asked *atomic.Int32) {
	t.Helper()
	healthy, err := url.Parse(newReviewForge(t, false).url)
	if err != nil {
		t.Fatal(err)
	}
	serve := httputil.NewSingleHostReverseProxy(healthy)
	asked = &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) <= refusals {
			w.Header().Set("WWW-Authenticate", `Basic realm="forge"`)
			http.Error(w, "refused", status)
			return
		}
		serve.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, asked
}

func TestACloneIsTriedAgainWhenTheForgeRefusesAFreshCredential(t *testing.T) {
	shortCredentialRefusalWaits(t)
	forgeURL, _ := refusingForge(t, http.StatusUnauthorized, 2)
	report := cloneOnly(t, forgeURL)
	if report.Summary == "git clone failed" {
		t.Fatalf("report = %+v, want the Run to go on after the forge accepted its credential", report)
	}
}

func TestACloneStopsAskingAForgeThatKeepsRefusing(t *testing.T) {
	shortCredentialRefusalWaits(t)
	for name, tc := range map[string]struct {
		status int
		want   int32
	}{
		"credential refused on every attempt": {http.StatusUnauthorized, 4},
		"access denied":                       {http.StatusForbidden, 1},
		"no such repository":                  {http.StatusNotFound, 1},
	} {
		t.Run(name, func(t *testing.T) {
			forgeURL, asked := refusingForge(t, tc.status, 1000)
			report := cloneOnly(t, forgeURL)
			if report.Outcome != work.OutcomeStuck || report.Summary != "git clone failed" {
				t.Errorf("report = %+v, want stuck", report)
			}
			if got := asked.Load(); got != tc.want {
				t.Errorf("the forge was asked %d times, want %d", got, tc.want)
			}
		})
	}
}

func TestARunThatEndsDuringThePauseClonesNoMore(t *testing.T) {
	original := credentialRefusalWaits
	credentialRefusalWaits = []time.Duration{time.Hour}
	t.Cleanup(func() { credentialRefusalWaits = original })
	forgeURL, asked := refusingForge(t, http.StatusUnauthorized, 1000)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	w := &Worker{Log: discardLog()}
	if _, err := w.clone(ctx, "development", forgeURL+"/webgrip/example.git", t.TempDir()+"/clone", "tok"); err == nil {
		t.Fatal("a refused clone succeeded")
	}
	if got := asked.Load(); got != 1 {
		t.Errorf("the forge was asked %d times, want 1", got)
	}
}

func TestACloneTheForgeRefusedNeedsAPerson(t *testing.T) {
	shortCredentialRefusalWaits(t)
	unauthorized := newReviewForge(t, false)
	unauthorized.set(forgeUnauthorized)
	absent := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(absent.Close)
	forbidden := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	}))
	t.Cleanup(forbidden.Close)
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(untrusted.Close)

	for name, url := range map[string]string{"unauthorized": unauthorized.url, "not found": absent.URL, "forbidden": forbidden.URL, "untrusted certificate": untrusted.URL} {
		t.Run(name, func(t *testing.T) {
			report := cloneOnly(t, url)
			if report.Outcome != work.OutcomeStuck || report.Summary != "git clone failed" || report.StuckReason == "" {
				t.Errorf("report = %+v, want stuck with git's own words", report)
			}
		})
	}
}

func cloneOnly(t *testing.T, forgeURL string) harness.OutcomeReport {
	t.Helper()
	w := New(Config{ForgeURL: forgeURL, DefaultForge: harness.ForgeForgejo, BuilderToken: "tok", RepoOwner: "webgrip",
		RepoName: "example", BaseBranch: "development", WorkDir: t.TempDir()}, &openSpecAdapter{}, llmbroker.Static{}, discardLog())
	claimed := &ClaimResponse{RunToken: "rt", Writes: true, WorkItem: work.WorkItem{ID: "1", ExternalID: "9", Title: "t"}}
	return w.execute(context.Background(), claimed, reviewBranch, "trace", "", "")
}

func TestAnUnavailableGatewayIsAnInfraFailureAndARefusalNeedsAPerson(t *testing.T) {
	for name, tc := range map[string]struct {
		status    int
		wantInfra bool
	}{
		"gateway down":      {http.StatusServiceUnavailable, true},
		"ploegd behind 502": {http.StatusBadGateway, true},
		"account refused":   {http.StatusConflict, false},
		"capability gone":   {http.StatusUnauthorized, false},
	} {
		t.Run(name, func(t *testing.T) {
			ploegd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "no key", tc.status)
			}))
			t.Cleanup(ploegd.Close)
			_, err := apiClientFor(ploegd.URL).Mint(context.Background(), llmbroker.MintRequest{RunToken: "rt"})
			if err == nil {
				t.Fatal("a refused mint returned a credential")
			}
			report := mintFailedReport(err)
			if tc.wantInfra {
				assertInfraFailure(t, report, work.FailureInfraLLM, "HTTP 50")
				return
			}
			if report.Outcome != work.OutcomeStuck || report.StuckReason != err.Error() {
				t.Errorf("report = %+v, want stuck with %q", report, err)
			}
		})
	}
}

func TestAMintThatReachesNobodyIsAnInfraFailure(t *testing.T) {
	ploegd := httptest.NewServer(http.NotFoundHandler())
	ploegd.Close()
	_, err := apiClientFor(ploegd.URL).Mint(context.Background(), llmbroker.MintRequest{RunToken: "rt"})
	if !errors.Is(err, errModelKeyUnavailable) {
		t.Fatalf("err = %v, want it marked as unavailable", err)
	}
	assertInfraFailure(t, mintFailedReport(err), work.FailureInfraLLM, "run control request failed")
}

func apiClientFor(url string) *APIClient {
	return &APIClient{Base: url, HC: http.DefaultClient}
}
