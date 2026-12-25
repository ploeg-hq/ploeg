//go:build unix

package worker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func withModelPatience(t *testing.T, patience time.Duration) {
	t.Helper()
	before := modelPatience
	modelPatience = patience
	t.Cleanup(func() { modelPatience = before })
}

func neverAnswers(_ http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	<-r.Context().Done()
}

func stopsMidAnswer(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	_, _ = io.WriteString(w, "data: {}\n\n")
	_ = http.NewResponseController(w).Flush()
	<-r.Context().Done()
}

// asksAgain calls the model with a deadline per call, as harnesses do, and
// asks again when no answer came. Then it ends the way inner does.
type asksAgain struct {
	calls   int
	timeout time.Duration
	inner   harness.Adapter
}

func (asksAgain) Name() string     { return "asks-again" }
func (asksAgain) ExpectsLLM() bool { return true }

func (a asksAgain) Run(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	ask := func() {
		callCtx, cancel := context.WithTimeout(ctx, a.timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(callCtx, http.MethodPost, env.LLM.BaseURL+"/chat/completions", strings.NewReader(`{}`))
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+env.LLM.APIKey)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
	if a.calls > 0 {
		for range a.calls {
			ask()
		}
		return a.inner.Run(ctx, spec, env)
	}
	loop, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for loop.Err() == nil {
			ask()
		}
	}()
	return a.inner.Run(ctx, spec, env)
}

type endsWith struct {
	report harness.OutcomeReport
	err    error
}

func (endsWith) Name() string     { return "ends" }
func (endsWith) ExpectsLLM() bool { return true }
func (e endsWith) Run(context.Context, harness.TaskSpec, harness.RunEnv) (harness.OutcomeReport, error) {
	return e.report, e.err
}

func runOnGateway(t *testing.T, gateway http.HandlerFunc, adapter harness.Adapter, idle, limit time.Duration, isolation string) (harness.OutcomeReport, error) {
	t.Helper()
	server := httptest.NewServer(gateway)
	t.Cleanup(server.Close)
	env := runEnv(t)
	env.LLM.BaseURL = server.URL
	env.IdleTimeout, env.Activity = idle, harness.NewActivity()
	report, mintErr, runErr := runAgent(context.Background(), discardLog(), &recordingBroker{key: "sk-real-run-key"},
		adapter, testTaskSpec(), env, llmbroker.MintRequest{RunToken: "abc123def456ff"}, limit, isolation)
	if mintErr != nil {
		t.Fatal(mintErr)
	}
	return resolveOutcome(adapter.Name(), report, runErr, nil, "", false, "item", "agent/vik-1", nil, true, true), runErr
}

func TestAModelThatNeverAnswersIsAnInfrastructureFailure(t *testing.T) {
	agentError := harness.OutcomeReport{Outcome: work.OutcomeFailed, FailureReason: string(work.FailureAgentError), Summary: "acp idle watchdog stopped the agent"}
	first := func(then http.HandlerFunc) func() http.HandlerFunc {
		return func() http.HandlerFunc {
			var asked atomic.Bool
			return func(w http.ResponseWriter, r *http.Request) {
				if asked.Swap(true) {
					then(w, r)
					return
				}
				answers(w, r)
			}
		}
	}
	for _, c := range []struct {
		name     string
		gateway  func() http.HandlerFunc
		patience time.Duration
		end      endsWith
		outcome  work.Outcome
		want     work.FailureReason
	}{
		{"the harness says nothing", first(neverAnswers), 100 * time.Millisecond, endsWith{}, work.OutcomeFailed, work.FailureInfraLLM},
		{"the answer stops halfway", first(stopsMidAnswer), 40 * time.Millisecond, endsWith{}, work.OutcomeFailed, work.FailureInfraLLM},
		{"the harness reports an agent error", first(neverAnswers), 100 * time.Millisecond, endsWith{report: agentError}, work.OutcomeFailed, work.FailureInfraLLM},
		{"the harness finished without it", first(neverAnswers), 100 * time.Millisecond, endsWith{report: harness.OutcomeReport{Outcome: work.OutcomeNoChangeNeeded}}, work.OutcomeNoChangeNeeded, ""},
		{"the harness dropped the calls at once", first(neverAnswers), time.Minute, endsWith{}, work.OutcomeNoChangeNeeded, ""},
		{"the system killed the harness", first(neverAnswers), 100 * time.Millisecond, endsWith{err: harness.ErrContainerLost}, work.OutcomeStuck, work.FailureAgentError},
	} {
		for mode, isolation := range map[string]string{"isolated key": KeyIsolationProxy, "observed": ""} {
			t.Run(c.name+", "+mode, func(t *testing.T) {
				withModelPatience(t, c.patience)
				got, _ := runOnGateway(t, c.gateway(), asksAgain{calls: 4, timeout: 60 * time.Millisecond, inner: c.end}, time.Minute, 0, isolation)
				if got.Outcome != c.outcome || got.FailureReason != string(c.want) {
					t.Fatalf("report = %s/%q %q, want %s/%q", got.Outcome, got.FailureReason, got.Summary, c.outcome, c.want)
				}
				if says := strings.Contains(got.Summary, modelSilent); says != (c.want == work.FailureInfraLLM) {
					t.Fatalf("summary %q names the silence: %v", got.Summary, says)
				}
			})
		}
	}
}

func TestAskingASilentModelAgainIsNoSignOfLife(t *testing.T) {
	withModelPatience(t, 200*time.Millisecond)
	adapter := asksAgain{timeout: 100 * time.Millisecond, inner: hangingAdapter(t, "exec sleep 60")}
	got, runErr := runOnGateway(t, neverAnswers, adapter, 600*time.Millisecond, 5*time.Second, KeyIsolationProxy)
	if !errors.Is(runErr, harness.ErrIdle) {
		t.Fatalf("run error = %v, want the idle limit", runErr)
	}
	if got.Outcome != work.OutcomeFailed || got.FailureReason != string(work.FailureInfraLLM) || !strings.Contains(got.Summary, modelSilent) {
		t.Fatalf("report = %s/%q %q, want infra_llm because the model was silent", got.Outcome, got.FailureReason, got.Summary)
	}
}

func TestAModelThatAnswersKeepsASilentHarnessAlive(t *testing.T) {
	withModelPatience(t, 200*time.Millisecond)
	slow := func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		answers(w, r)
	}
	adapter := asksAgain{timeout: time.Second, inner: hangingAdapter(t, "exec sleep 2")}
	if _, runErr := runOnGateway(t, slow, adapter, 900*time.Millisecond, 10*time.Second, KeyIsolationProxy); runErr != nil {
		t.Fatalf("run error = %v, want none while the model answers", runErr)
	}
}
