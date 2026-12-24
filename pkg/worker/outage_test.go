package worker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

func TestACloneTheForgeRefusedNeedsAPerson(t *testing.T) {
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
