package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// givesUpAfterCalls calls the model once per route and then ends the way an
// agent does when it cannot go on.
type givesUpAfterCalls struct {
	routes []string
	report harness.OutcomeReport
}

func (givesUpAfterCalls) Name() string     { return "gives-up" }
func (givesUpAfterCalls) ExpectsLLM() bool { return true }

func (a givesUpAfterCalls) Run(ctx context.Context, _ harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	for _, route := range a.routes {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, env.LLM.BaseURL+route, strings.NewReader(`{}`))
		if err != nil {
			return harness.OutcomeReport{}, err
		}
		req.Header.Set("Authorization", "Bearer "+env.LLM.APIKey)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
	return a.report, nil
}

func refuses(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func answers(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"choices":[]}`) }

func drops(w http.ResponseWriter, _ *http.Request) { panic(http.ErrAbortHandler) }

func breaksOff(w http.ResponseWriter, _ *http.Request) {
	_, _ = io.WriteString(w, "data: {}\n\n")
	_ = http.NewResponseController(w).Flush()
	panic(http.ErrAbortHandler)
}

func TestAgentThatStopsBecauseTheModelIsDownIsAnInfrastructureFailure(t *testing.T) {
	agentError := harness.OutcomeReport{
		Outcome: work.OutcomeFailed, FailureReason: string(work.FailureAgentError), Summary: "acp agent exited before answering the prompt",
	}
	const call = "/chat/completions"
	cases := []struct {
		name    string
		answers []http.HandlerFunc
		routes  []string
		report  harness.OutcomeReport
		want    work.FailureReason
		says    string
	}{
		{"the model is loading", []http.HandlerFunc{answers, refuses(503, `{"error":{"message":"Loading model","type":"unavailable_error","code":503}}`)}, nil, agentError, work.FailureInfraLLM, "the model provider is unavailable"},
		{"LiteLLM has no healthy deployment left", []http.HandlerFunc{answers, refuses(429, `{"error":{"message":"No deployments available for selected model, Try again in 5 seconds"}}`)}, nil, agentError, work.FailureInfraLLM, "rate limiting"},
		{"the gateway drops the connection", []http.HandlerFunc{answers, drops}, nil, agentError, work.FailureInfraLLM, gatewayUnreachable},
		{"the answer breaks off", []http.HandlerFunc{answers, breaksOff}, nil, agentError, work.FailureInfraLLM, gatewayBrokeOff},
		{"the agent got past the outage", []http.HandlerFunc{refuses(503, `{}`), answers}, nil, agentError, work.FailureAgentError, ""},
		{"the prompt is too long", []http.HandlerFunc{answers, refuses(400, `{"error":{"message":"litellm.ContextWindowExceededError: maximum context length is 32768"}}`)}, nil, agentError, work.FailureAgentError, ""},
		{"the Run's own budget is spent", []http.HandlerFunc{answers, refuses(429, `{"error":{"message":"Budget has been exceeded! Key=ploeg-1 Current cost: 1.0","type":"budget_exceeded"}}`)}, nil, agentError, work.FailureAgentError, ""},
		{"a tool of the gateway is down", []http.HandlerFunc{answers, refuses(503, `{}`)}, []string{call, "/mcp"}, agentError, work.FailureAgentError, ""},
		{"the harness exits cleanly and says nothing", []http.HandlerFunc{answers, refuses(401, `{"error":{"message":"litellm.AuthenticationError: OpenAIException - Incorrect API key provided","type":"invalid_request_error"}}`)}, nil, harness.OutcomeReport{}, work.FailureInfraLLM, "the model provider refused the gateway's credential"},
		{"the Run's own budget ends a harness that says nothing", []http.HandlerFunc{answers, refuses(429, `{"error":{"message":"Budget has been exceeded! Key=ploeg-1 Current cost: 1.0","type":"budget_exceeded"}}`)}, nil, harness.OutcomeReport{}, work.FailureAgentError, "the Run's own model budget is spent"},
		{"a team's budget ends a harness that says nothing", []http.HandlerFunc{answers, refuses(429, `{"error":{"message":"Budget has been exceeded! Team=agents Current cost: 50.0, Max budget: 50.0","type":"budget_exceeded"}}`)}, nil, harness.OutcomeReport{}, work.FailureSharedBudgetSpent, "budget"},
		{"a removed model ends a harness that says nothing", []http.HandlerFunc{answers, refuses(404, `{"error":{"message":"The model has been deprecated","code":"model_not_found"}}`)}, nil, harness.OutcomeReport{}, work.FailureAgentError, "the model is not available"},
		{"the harness says nothing after an answer", []http.HandlerFunc{refuses(503, `{}`), answers}, nil, harness.OutcomeReport{}, "", ""},
		{"the agent finished anyway", []http.HandlerFunc{refuses(503, `{}`)}, nil, harness.OutcomeReport{Outcome: work.OutcomeNoChangeNeeded}, "", ""},
	}
	for _, c := range cases {
		for mode, isolation := range map[string]string{"isolated key": KeyIsolationProxy, "observed": ""} {
			t.Run(c.name+", "+mode, func(t *testing.T) {
				var called atomic.Int32
				gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					c.answers[called.Add(1)-1](w, r)
				}))
				defer gateway.Close()
				routes := c.routes
				for range c.answers[len(routes):] {
					routes = append(routes, call)
				}
				env := runEnv(t)
				env.LLM.BaseURL = gateway.URL
				env.IdleTimeout, env.Activity = time.Minute, &harness.Activity{}

				got, mintErr, runErr := runAgent(context.Background(), discardLog(), &recordingBroker{key: "sk-real-run-key"},
					givesUpAfterCalls{routes: routes, report: c.report}, testTaskSpec(), env, llmbroker.MintRequest{RunToken: "abc123def456ff"}, 0, isolation)
				if mintErr != nil || runErr != nil {
					t.Fatalf("mint=%v run=%v", mintErr, runErr)
				}
				if next := int(called.Load()); next != len(c.answers) {
					t.Fatalf("the gateway answered %d calls, want %d", next, len(c.answers))
				}
				outcome := c.report.Outcome
				if c.want != "" {
					outcome = work.OutcomeFailed
				}
				if got.FailureReason != string(c.want) || !strings.Contains(got.Summary, c.says) || got.Outcome != outcome {
					t.Fatalf("report = %s/%q %q, want %s/%q saying %q", got.Outcome, got.FailureReason, got.Summary, outcome, c.want, c.says)
				}
			})
		}
	}
}

func TestARunThatLostItsModelIsNotReadAsFinishedWork(t *testing.T) {
	lost := blameModelFailure(harness.OutcomeReport{Usage: &harness.Usage{CostUSD: 0.02}}, "openhands", modelOutageOf("the model provider refused the gateway's credential"))
	const pr = "https://forge.example/pulls/7"
	for _, c := range []struct {
		name      string
		prURL     string
		prExisted bool
		writes    bool
		want      work.Outcome
	}{
		{"a writer without a pull request", "", false, true, work.OutcomeFailed},
		{"a writer on its open pull request", pr, true, true, work.OutcomeFailed},
		{"a reader of the pull request", pr, true, false, work.OutcomeFailed},
		{"a writer that had opened its pull request", pr, false, true, work.OutcomePROpened},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := resolveOutcome("openhands", lost, nil, nil, c.prURL, c.prExisted, "Add a search box", "agent/1", nil, true, c.writes)
			if got.Outcome != c.want || got.FailureReason != string(work.FailureInfraLLM) || !strings.Contains(got.Summary, "refused the gateway's credential") {
				t.Fatalf("report = %s/%q %q, want %s/infra_llm naming the refusal", got.Outcome, got.FailureReason, got.Summary, c.want)
			}
		})
	}
}

type chargingBroker struct {
	recordingBroker
	spend float64
}

func (b *chargingBroker) Spend(context.Context, llmbroker.Credential) (float64, error) {
	return b.spend, nil
}

func TestAModelThatCostsNothingStillDidItsWork(t *testing.T) {
	for _, c := range []struct {
		name  string
		calls int
		spend float64
		want  work.Outcome
	}{
		{"a free model answered and there was nothing to change", 2, 0, work.OutcomeNoChangeNeeded},
		{"a priced model answered", 2, 0.02, work.OutcomeNoChangeNeeded},
		{"the harness never called its model", 0, 0, work.OutcomeFailed},
	} {
		for mode, isolation := range map[string]string{"isolated key": KeyIsolationProxy, "observed": ""} {
			t.Run(c.name+", "+mode, func(t *testing.T) {
				t.Parallel()
				gateway := httptest.NewServer(http.HandlerFunc(answers))
				defer gateway.Close()
				env := runEnv(t)
				env.LLM.BaseURL = gateway.URL
				env.IdleTimeout, env.Activity = time.Minute, &harness.Activity{}

				broker := &chargingBroker{recordingBroker: recordingBroker{key: "sk-real-run-key"}, spend: c.spend}
				agent := givesUpAfterCalls{routes: slices.Repeat([]string{"/chat/completions"}, c.calls)}
				report, mintErr, runErr := runAgent(context.Background(), discardLog(), broker, agent, testTaskSpec(), env,
					llmbroker.MintRequest{RunToken: "abc123def456ff"}, 0, isolation)
				if mintErr != nil || runErr != nil {
					t.Fatalf("mint=%v run=%v", mintErr, runErr)
				}
				got := resolveOutcome("openhands", report, runErr, nil, "", false, "Check the footer", "agent/1", nil, true, true)
				if got.Outcome != c.want {
					t.Fatalf("report = %s/%q %q, want %s", got.Outcome, got.FailureReason, got.Summary, c.want)
				}
				if got.Usage != nil && got.Usage.CostUSD != c.spend {
					t.Fatalf("cost = %v, want %v", got.Usage.CostUSD, c.spend)
				}
			})
		}
	}
}
