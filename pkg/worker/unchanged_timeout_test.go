package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	saysWhatItMisses = `emit '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"I cannot find the signature of Parse."}}}}'`
	worksForever     = `
      while :; do sleep 0.1; done`
	commitsOnItsBranch = `
      printf 'func main() {}\n' >> main.go
      git checkout -q -b ` + writerBranch + ` >&2 && git commit -qam 'step one' >&2`
)

type timeLimit struct {
	name            string
	prompt, harness time.Duration
}

func timeLimits() []timeLimit {
	return []timeLimit{
		{"the adapter's prompt limit", 6 * time.Second, 0},
		{"the worker's harness limit", 30 * time.Second, 8 * time.Second},
	}
}

func runWriterOutOfTime(t *testing.T, forge *writerForge, limit timeLimit, steps string) harness.OutcomeReport {
	t.Helper()
	var rec checkpointRecorder
	w := New(Config{APIURL: rec.server(t), ForgeURL: forge.url, DefaultForge: harness.ForgeForgejo, BuilderToken: "tok",
		RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development", WorkDir: t.TempDir(), HarnessTimeout: limit.harness},
		acpAgentWithin(t, limit.prompt, shellToolCall+"\n"+saysWhatItMisses+steps+worksForever, ":"), llmbroker.Static{}, discardLog())
	claimed := &ClaimResponse{RunToken: "rt", Role: "builder", Writes: true, WorkItem: work.WorkItem{ID: "1", ExternalID: "7", Title: "t"}}
	return w.execute(context.Background(), claimed, writerBranch, "trace", "", "")
}

func TestWriterOutOfTimeWithoutAChangeWaitsForAPerson(t *testing.T) {
	t.Parallel()
	for _, limit := range timeLimits() {
		for name, branchExists := range map[string]bool{"first attempt": false, "an earlier attempt left its branch": true} {
			t.Run(limit.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				report := runWriterOutOfTime(t, newWriterForge(t, branchExists, pullsNone), limit, "")
				wantStuck(t, report, "a second Run would stop at the same point", "without changing a file", "I cannot find the signature of Parse.")
				if report.FailureReason != string(work.FailureTimeout) {
					t.Errorf("failure reason = %q, want %q", report.FailureReason, work.FailureTimeout)
				}
			})
		}
	}
}

func TestWriterOutOfTimeWithAChangeIsTriedAgain(t *testing.T) {
	t.Parallel()
	for _, limit := range timeLimits() {
		for name, steps := range map[string]string{
			"an uncommitted edit": `
      printf 'func main() {}\n' >> main.go`,
			"a commit that was not pushed": commitsOnItsBranch,
			"a pushed step":                commitsOnItsBranch + ` && git push -q origin ` + writerBranch + ` >&2`,
		} {
			t.Run(limit.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				report := runWriterOutOfTime(t, newWriterForge(t, false, pullsNone), limit, steps)
				if report.Outcome != work.OutcomeFailed || report.FailureReason != string(work.FailureTimeout) {
					t.Fatalf("report = %+v, want failed for %q", report, work.FailureTimeout)
				}
			})
		}
	}
}

func TestWriterOutOfTimeIsTriedAgainWhenTheForgeCannotSayWhatItDelivered(t *testing.T) {
	t.Parallel()
	report := runWriterOutOfTime(t, newWriterForge(t, false, pullsFailAfterFirstRead), timeLimits()[0], "")
	if report.Outcome != work.OutcomeFailed {
		t.Fatalf("report = %+v, want failed: Ploeg does not know that nothing was delivered", report)
	}
}

type outOfTimeAdapter struct{ name string }

func (a outOfTimeAdapter) Name() string   { return a.name }
func (outOfTimeAdapter) ExpectsLLM() bool { return false }
func (outOfTimeAdapter) Run(context.Context, harness.TaskSpec, harness.RunEnv) (harness.OutcomeReport, error) {
	return harness.OutcomeReport{Outcome: work.OutcomeFailed, Summary: "stopped", FailureReason: string(work.FailureTimeout)}, nil
}

func TestOnlyACheckoutTheWorkerCanSeeShowsThatNothingChanged(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]work.Outcome{"exec": work.OutcomeStuck, "claude-environment": work.OutcomeFailed} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			report := runWriter(t, outOfTimeAdapter{name: name})
			if report.Outcome != want {
				t.Fatalf("report = %+v, want %s", report, want)
			}
		})
	}
}

type outOfTimeAfterCall struct {
	givesUpAfterCalls
	reports harness.OutcomeReport
}

func (a outOfTimeAfterCall) Run(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	_, _ = a.givesUpAfterCalls.Run(ctx, spec, env)
	if a.reports.Outcome != "" {
		return a.reports, nil
	}
	<-ctx.Done()
	return harness.OutcomeReport{}, ctx.Err()
}

func TestAHarnessOutOfTimeBecauseTheModelIsDownIsNotBlamed(t *testing.T) {
	t.Parallel()
	promptLimit := harness.OutcomeReport{Outcome: work.OutcomeFailed, Summary: "stopped", FailureReason: string(work.FailureTimeout)}
	for _, c := range []struct {
		name    string
		answer  http.HandlerFunc
		reports harness.OutcomeReport
		want    work.FailureReason
	}{
		{"prompt limit, the model is down", refuses(503, `{}`), promptLimit, work.FailureInfraLLM},
		{"prompt limit, the model answers", answers, promptLimit, work.FailureTimeout},
		{"harness limit, the model is down", refuses(503, `{}`), harness.OutcomeReport{}, work.FailureInfraLLM},
		{"harness limit, the model answers", answers, harness.OutcomeReport{}, work.FailureTimeout},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			gateway := httptest.NewServer(c.answer)
			defer gateway.Close()
			env := runEnv(t)
			env.LLM.BaseURL = gateway.URL
			env.IdleTimeout, env.Activity = time.Minute, harness.NewActivity()

			report, mintErr, runErr := runAgent(context.Background(), discardLog(), &recordingBroker{key: "sk-real-run-key"},
				outOfTimeAfterCall{givesUpAfterCalls{routes: []string{"/chat/completions"}}, c.reports}, testTaskSpec(), env,
				llmbroker.MintRequest{RunToken: "abc123def456ff"}, 2*time.Second, KeyIsolationProxy)
			if mintErr != nil {
				t.Fatal(mintErr)
			}
			got := resolveOutcome("acp", report, runErr, nil, "", false, "item", writerBranch, nil, true, true)
			if got.Outcome != work.OutcomeFailed || got.FailureReason != string(c.want) {
				t.Fatalf("report = %+v, want failed for %q", got, c.want)
			}
			if c.want == work.FailureInfraLLM && !strings.Contains(got.Summary, "the model provider is unavailable") {
				t.Errorf("summary = %q, want it to name the outage", got.Summary)
			}
		})
	}
}
