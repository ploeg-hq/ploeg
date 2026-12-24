package shiftengine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
)

// A failed writing Run re-opens its own Round, capped (ADR-0019). A failed
// reading Run does too, under the same budgets (ADR-0043, failedreader.go).
//
// A Round that loses its WRITER loses the work: the branch was never written,
// and every later Round is then reasoning about something that does not
// exist. Left alone, the reviewer reviews nothing, returns `approve`, and the
// Shift closes `review_approved` with no pull request — the most reassuring
// close reason there is, for a Shift that produced nothing.
//
// `failed` is not the agent's word. It is the sweeper's verdict on a pod that
// stopped renewing (ExpireRuns), which is precisely what makes it retryable
// and precisely what distinguishes it from `stuck` (R4: a stuck Outcome says a
// human is needed, and no retry fixes that).

const (
	// reasonWriterFailed is the close reason when a writing Role has used up
	// its attempts inside one Round.
	reasonWriterFailed = "writing_run_failed_repeatedly"
	// reasonInfraFailed is the close reason when the writing Role never got a
	// real attempt because the pods kept dying under it. A different reason
	// from reasonWriterFailed on purpose: it sends a person to the cluster,
	// not to the ticket.
	reasonInfraFailed = "writing_run_killed_repeatedly"
)

// awaitsRetry reports whether a Role that failed on infrastructure must still
// wait before the Round re-opens, and whether an earlier evaluation already
// found that out. The Shift stays open meanwhile and every sweep evaluates it
// again; no pending Run exists, so no worker starts for it.
func (e *Engine) awaitsRetry(si store.ShiftInfo, failed []store.FailedRun) (waiting, known bool) {
	var longest store.FailedRun
	attempts := 0
	for _, f := range failed {
		if f.Shadow || f.Exhausted() {
			continue
		}
		attempts += f.Attempts
		if f.RetryIn > longest.RetryIn {
			longest = f
		}
	}
	if longest.RetryIn == 0 {
		e.retryWaits.Delete(si.ID)
		return false, false
	}
	previous, _ := e.retryWaits.Swap(si.ID, attempts)
	if previous == attempts {
		return true, true
	}
	e.Log.Warn("infrastructure failed a Run again; its Round waits before the next attempt",
		"shift", si.ID, "work_item", si.WorkItemID, "round", si.Round, "role", longest.Role,
		"infra_attempts", longest.InfraAttempts, "max", store.MaxInfraFailures,
		"retry_in", longest.RetryIn.Round(time.Second).String())
	return true, false
}

func (e *Engine) retryFailedRuns(ctx context.Context, si store.ShiftInfo, failed []store.FailedRun, reports []store.RunReport) (bool, error) {
	for i := range failed {
		if failed[i].Writes {
			return e.retryFailedWriter(ctx, si, &failed[i], reports)
		}
	}
	return e.retryFailedReaders(ctx, si, failed)
}

// retryFailedWriter re-opens the current Round when its writing Run failed and
// attempts remain, or closes the Shift when they do not.
//
// Returns handled=true when it has taken the decision — the caller must not go
// on to advance the plan.
func (e *Engine) retryFailedWriter(ctx context.Context, si store.ShiftInfo, writer *store.FailedRun, reports []store.RunReport) (bool, error) {
	// Infrastructure gets its own, larger budget. A pod the cluster killed
	// says nothing about the work, so spending the Round's three attempts on
	// evictions parks a ticket that was never actually tried — which is
	// exactly how shift 73 reached needs_human on 2026-08-13 having run one
	// real agent. ExpireLeases has always counted these apart on the pre-Shift
	// path (store.MaxInfraFailures); the Shift path now does too.
	if writer.InfraAttempts >= store.MaxInfraFailures {
		e.Log.Error("writing Run was killed by infrastructure too many times; parking the shift",
			"shift", si.ID, "round", si.Round, "role", writer.Role,
			"infra_attempts", writer.InfraAttempts, "agent_attempts", writer.AgentAttempts())
		return true, e.close(ctx, si, reasonInfraFailed,
			fmt.Sprintf("shift stopped: %s was killed %d times in round %d before it could finish — the runs never failed on the work, so look at the cluster (evictions, node pressure, image pulls), the forge and the model gateway, not the ticket",
				writer.Role, writer.InfraAttempts, si.Round)+lastRunSaid(reports),
			false, reports)
	}

	if writer.AgentAttempts() >= store.MaxRunAttempts {
		e.Log.Warn("writing Run failed too many times; parking the shift",
			"shift", si.ID, "round", si.Round, "role", writer.Role,
			"agent_attempts", writer.AgentAttempts(), "infra_attempts", writer.InfraAttempts)
		return true, e.close(ctx, si, reasonWriterFailed,
			fmt.Sprintf("shift stopped: %s failed %d times in round %d without writing the branch — a person should look at why the run keeps dying",
				writer.Role, writer.AgentAttempts(), si.Round),
			false, reports)
	}

	attempt, err := e.Store.ReopenRound(ctx, si.ID, si.Round,
		[]store.Role{{Name: writer.Role, Writes: true, Cap: e.capFor(si.Team, writer.Role), Selection: e.selection(si.Team, writer.Role)}})
	if err != nil {
		// Losing the race to the other evaluator is not an error: the Round
		// has been reopened, which is the outcome we wanted.
		e.Log.Info("could not reopen the round for a failed writer; another evaluator may have",
			"shift", si.ID, "round", si.Round, "role", writer.Role, "err", err)
		return true, nil
	}
	e.Log.Info("reopened the round after its writing Run failed",
		"shift", si.ID, "round", si.Round, "role", writer.Role, "attempt", attempt,
		"max", store.MaxRunAttempts)
	return true, nil
}

func lastRunSaid(reports []store.RunReport) string {
	last, ok := lastReportedRun(reports)
	if !ok || strings.TrimSpace(last.Summary) == "" {
		return ""
	}
	return ". The last Run said: " + strings.TrimSpace(last.Summary)
}

// capFor recovers a Role's per-Run spending cap from the Team's plan, so a
// retry is authorized on the same terms as the attempt it replaces.
func (e *Engine) capFor(team, role string) float64 {
	tp, ok, _ := e.planFor(team)
	if !ok {
		return 0
	}
	for _, rd := range tp.Rounds {
		for _, r := range rd.Roles {
			if r.Name == role {
				return float64(r.Cap)
			}
		}
	}
	return 0
}
