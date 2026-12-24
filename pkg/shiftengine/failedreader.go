package shiftengine

import (
	"context"
	"fmt"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func readerAttemptsSpent(f store.FailedRun) bool {
	return f.InfraAttempts >= store.MaxInfraFailures || f.AgentAttempts() >= store.MaxRunAttempts
}

func (e *Engine) retryFailedReaders(ctx context.Context, si store.ShiftInfo, failed []store.FailedRun) (bool, error) {
	var retry []store.Role
	for _, f := range failed {
		if f.Shadow {
			e.Log.Info("a shadow Run failed; it is not retried and its review is recorded as missing (ADR-0096)",
				"shift", si.ID, "round", si.Round, "role", f.Role)
			continue
		}
		if readerAttemptsSpent(f) {
			e.Log.Warn("a reading Run failed and its attempts are spent; its review is missing from this Round",
				"shift", si.ID, "round", si.Round, "role", f.Role,
				"agent_attempts", f.AgentAttempts(), "infra_attempts", f.InfraAttempts)
			continue
		}
		retry = append(retry, store.Role{Name: f.Role, Writes: false, Cap: e.capFor(si.Team, f.Role), Selection: e.selection(si.Team, f.Role)})
	}
	if len(retry) == 0 {
		return false, nil
	}
	attempt, err := e.Store.ReopenRound(ctx, si.ID, si.Round, retry)
	if err != nil {
		e.Log.Info("could not reopen the round for a failed reader; another evaluator may have",
			"shift", si.ID, "round", si.Round, "roles", len(retry), "err", err)
		return true, nil
	}
	e.Log.Info("reopened the round after a reading Run failed",
		"shift", si.ID, "round", si.Round, "roles", len(retry), "attempt", attempt, "max", store.MaxRunAttempts)
	return true, nil
}

type absentReview struct {
	role, failureReason string
	attempts            int
	othersReviewed      bool
}

func (a absentReview) message() string {
	reason := a.failureReason
	if reason == "" {
		reason = "no failure reason recorded"
	}
	if a.othersReviewed {
		return fmt.Sprintf("not reviewed by every agent: %s Run failed (%s) after %d attempt(s). Agent review incomplete; a person is asked to review and merge",
			a.role, reason, a.attempts)
	}
	return fmt.Sprintf("not reviewed by an agent: %s Run failed (%s) after %d attempt(s). Agent review unavailable; a person is asked to review and merge",
		a.role, reason, a.attempts)
}

// lastReviewRound is the last Round of acting reading Runs after the last
// writing Round, or 0 when nobody was to review the change.
func lastReviewRound(reports []store.RunReport) int {
	lastWriterRound := 0
	for _, r := range reports {
		if r.Writes && r.Round > lastWriterRound {
			lastWriterRound = r.Round
		}
	}
	reviewRound := 0
	for _, r := range reports {
		if !r.Writes && !r.Shadow && r.Round > lastWriterRound && r.Round > reviewRound {
			reviewRound = r.Round
		}
	}
	return reviewRound
}

// noVerdictMessage says that the review of the change ended without a verdict,
// so a person does not read a finished plan as an approved change. It is empty
// when a reviewer gave one, or when the plan has no review.
func noVerdictMessage(reports []store.RunReport) string {
	round, reviewer, findings := lastReviewRound(reports), "", false
	for _, r := range reports {
		if round == 0 || r.Round != round || r.Writes || r.Shadow || r.Outcome == "" || r.Outcome == string(work.OutcomeFailed) {
			continue
		}
		if r.Verdict != "" {
			return ""
		}
		reviewer = r.Role
		findings = findings || strings.TrimSpace(r.Findings) != ""
	}
	switch {
	case reviewer == "":
		return ""
	case findings:
		return reviewer + " gave no verdict on the change. Read its findings on the pull request; a person is asked to review and merge"
	}
	return reviewer + " finished without leaving a review, so no agent reviewed the change; a person is asked to review and merge"
}

func missingReview(reports []store.RunReport) (absentReview, bool) {
	reviewRound := lastReviewRound(reports)
	if reviewRound == 0 {
		return absentReview{}, false
	}
	var roles []string
	byRole := map[string]*absentReview{}
	reviewed := map[string]bool{}
	for _, r := range reports {
		if r.Writes || r.Shadow || r.Round != reviewRound {
			continue
		}
		if _, seen := byRole[r.Role]; !seen {
			roles = append(roles, r.Role)
			byRole[r.Role] = &absentReview{role: r.Role}
		}
		switch r.Outcome {
		case string(work.OutcomeFailed):
			byRole[r.Role].attempts++
			byRole[r.Role].failureReason = r.FailureReason
		case "":
		default:
			reviewed[r.Role] = true
		}
	}
	for _, role := range roles {
		if !reviewed[role] && byRole[role].attempts > 0 {
			missing := *byRole[role]
			missing.othersReviewed = len(reviewed) > 0
			return missing, true
		}
	}
	return absentReview{}, false
}
