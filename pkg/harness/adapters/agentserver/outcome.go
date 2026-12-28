package agentserver

import (
	"context"
	"errors"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/litellm"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const codeMaxIterations = "MaxIterationsReached"

// notStarted reports a server that never took the prompt: a problem with the
// pod, not with the ticket.
func notStarted(err error, output []byte) harness.OutcomeReport {
	return harness.OutcomeReport{
		Outcome: work.OutcomeFailed, Summary: "the OpenHands Agent Server did not start",
		FailureReason: string(work.FailureInfraNode),
		StuckReason:   withOutput(err.Error(), output),
	}
}

// outcome maps how a conversation ended onto a report. It never says that a
// pull request exists: the worker asks the forge. A finished conversation
// therefore carries no outcome of its own.
func outcome(ctx context.Context, s *session, end ending, output []byte) harness.OutcomeReport {
	report := harness.OutcomeReport{Usage: s.tally()}
	failed := func(summary string, reason work.FailureReason, detail string) harness.OutcomeReport {
		report.Outcome, report.Summary, report.FailureReason, report.StuckReason = work.OutcomeFailed, summary, string(reason), detail
		return report
	}
	stuck := func(summary, detail string) harness.OutcomeReport {
		report.Outcome, report.Summary, report.StuckReason = work.OutcomeStuck, summary, detail
		return report
	}
	switch {
	case errors.Is(end.err, harness.ErrYielded), errors.Is(end.err, harness.ErrIdle):
		return report
	case ctx.Err() != nil:
		return failed("the agent run was cancelled: the lease was lost", work.FailureLeaseLost, clip(s.lastMessage, 400))
	case s.id == "" && end.err != nil:
		return failed("the OpenHands Agent Server did not take the conversation", work.FailureInfraNode, withOutput(end.err.Error(), output))
	case end.err != nil:
		detail := withOutput(end.err.Error(), output)
		if killed := harness.KilledReason(end.err); killed != "" {
			detail = killed + "\n\n" + detail
		}
		return failed("the OpenHands Agent Server stopped before the agent was done", work.FailureAgentError, detail)
	}
	switch end.status {
	case statusFinished:
		return report
	case statusStuck:
		return stuck("the agent kept repeating itself", detailed("OpenHands stopped the agent because it repeated the same steps without getting further", s))
	case statusError:
		if s.failure == nil {
			return failed("the agent stopped with an error", work.FailureAgentError, withOutput(s.lastMessage, output))
		}
		said := clip(s.failure.Code+": "+s.failure.Detail, 2000)
		if s.failure.Code == codeMaxIterations {
			return stuck("the agent ran out of turns before finishing", detailed("the agent used all its turns; a retry will loop the same way, so the ticket likely needs splitting", s))
		}
		gateway := litellm.ClassifyError(0, []byte(s.failure.Detail))
		if gateway.SharedBudgetSpent() {
			return failed("the agent stopped: "+gateway.BudgetSpent(), work.FailureSharedBudgetSpent, said)
		}
		if gateway.Kind != litellm.ErrorUnknown || strings.HasPrefix(s.failure.Code, "LLM") {
			return failed("the agent's model call failed", work.FailureInfraLLM, said)
		}
		return failed("the agent stopped with an error", work.FailureAgentError, said)
	}
	return stuck("the agent stopped without finishing", detailed("the conversation came to rest as "+end.status, s))
}

func detailed(reason string, s *session) string {
	if s.lastMessage != "" {
		reason += ". Last agent message: " + clip(s.lastMessage, 400)
	}
	return reason
}

func withOutput(reason string, output []byte) string {
	if tail := strings.TrimSpace(string(output)); tail != "" {
		return strings.TrimSpace(reason + " | output: " + tail)
	}
	return reason
}

// tally is nil when the conversation never started, which the worker reads as
// unknown.
func (s *session) tally() *harness.Usage {
	if s.id == "" {
		return nil
	}
	calls := s.toolCalls
	u := &harness.Usage{SessionID: s.id, ToolCalls: &calls, ToolCallsByKind: s.toolsByKind}
	var cached int64
	for _, m := range s.usage.Stats.ByUsage {
		u.InputTokens += m.Tokens.Prompt
		u.OutputTokens += m.Tokens.Completion
		u.CostUSD += m.CostUSD
		cached += m.Tokens.CacheRead
	}
	if cached > 0 {
		u.CacheReadInputTokens = &cached
	}
	return u
}
