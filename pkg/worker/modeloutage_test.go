package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
		{"the agent finished anyway", []http.HandlerFunc{refuses(503, `{}`)}, nil, harness.OutcomeReport{Outcome: work.OutcomeNoChangeNeeded}, "", ""},
	}
	for _, c := range cases {
		for mode, isolation := range map[string]string{"isolated key": KeyIsolationProxy, "observed": ""} {
			t.Run(c.name+", "+mode, func(t *testing.T) {
				next := 0
				gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					answer := c.answers[next]
					next++
					answer(w, r)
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
				if next != len(c.answers) {
					t.Fatalf("the gateway answered %d calls, want %d", next, len(c.answers))
				}
				if got.FailureReason != string(c.want) || !strings.Contains(got.Summary, c.says) || got.Outcome != c.report.Outcome {
					t.Fatalf("report = %s/%q %q, want %s/%q saying %q", got.Outcome, got.FailureReason, got.Summary, c.report.Outcome, c.want, c.says)
				}
			})
		}
	}
}
