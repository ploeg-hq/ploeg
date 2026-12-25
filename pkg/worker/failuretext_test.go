package worker

import (
	"errors"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestResolveOutcome_AFailedRunSaysWhatItsAdapterSaidBeforeTheHarnessOutput(t *testing.T) {
	const said, printed = "The tool runner stopped", `[claude-code:unrecognized_model] {"model":"local-x"}`
	exit := errors.New("exit status 1")
	failed := func(stuckReason string, prURL string, prExisted bool) harness.OutcomeReport {
		return resolveOutcome("claude-code", harness.OutcomeReport{StuckReason: stuckReason}, exit, nil, prURL, prExisted, "t", "b", []byte(printed), true, true)
	}
	if got := failed(said, "", false); got.Outcome != work.OutcomeStuck || got.StuckReason != said || got.FailureReason != string(work.FailureAgentError) {
		t.Errorf("report = %+v, want stuck on %q", got, said)
	}
	if got := failed("", "", false).StuckReason; got != printed {
		t.Errorf("reason without an account = %q, want the harness's output", got)
	}
	if got := failed(said, "https://forge/o/r/pulls/9", false); got.Outcome != work.OutcomePROpened || got.StuckReason != said {
		t.Errorf("report = %+v, want the pull request with %q", got, said)
	}
}

func TestResolveOutcome_AFailureOfAStoppedRunIsTheStop(t *testing.T) {
	report := harness.OutcomeReport{Outcome: work.OutcomeFailed, FailureReason: string(work.FailureAgentError), StuckReason: "API Error: Connection error."}
	exit := errors.New("exit status 1")
	for name, c := range map[string]struct {
		ctxErr error
		want   work.FailureReason
	}{
		"nothing stopped it":     {nil, work.FailureAgentError},
		"the pod shut down":      {errTerminated, work.FailureInfraNode},
		"another worker owns it": {errors.New("lease lost"), work.FailureLeaseLost},
	} {
		got := resolveOutcome("claude-code", report, exit, c.ctxErr, "", false, "t", "b", nil, true, true)
		if got.Outcome != work.OutcomeFailed || got.FailureReason != string(c.want) {
			t.Errorf("%s: report = %+v, want failed with %s", name, got, c.want)
		}
	}
}

func TestBlameModelFailure_AFailedModelCallOfClaudeCodeSpendsAnInfrastructureRetry(t *testing.T) {
	report := harness.OutcomeReport{Outcome: work.OutcomeFailed, FailureReason: string(work.FailureAgentError), Summary: "claude-code stopped because a model call failed"}
	got := blameModelFailure(report, "claude-code", modelOutageOf("the model provider is unavailable"))
	if got.FailureReason != string(work.FailureInfraLLM) || !strings.HasSuffix(got.Summary, ": the model provider is unavailable") {
		t.Errorf("report = %+v, want infra_llm with the cause", got)
	}
}
