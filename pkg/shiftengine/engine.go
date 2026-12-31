// Package shiftengine owns the Shift lifecycle: when a Shift opens, how a
// Round advances, when a Shift closes, and what happens when either is left
// half-done (run-multi-agent-shifts, shift-orchestration spec).
//
// Every rule lives here and is called from two places with the same
// idempotent semantics — the fast path (webhook ingest opens, an outcome
// report evaluates) and the sweeper tick (EvaluateAll repairs whatever a
// crash left behind). That is the same claim/sweeper split the lease manager
// uses: the pipeline must never depend on a request handler surviving to the
// end of its function (R2). Advancement is derived from Run state, never
// reported by an agent.
package shiftengine

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// Engine drives Shifts for planned teams. Teams without a plan are invisible
// to it: their dispatch path is untouched.
type Engine struct {
	Store *store.Store
	Plans plan.Plans
	// Runtime returns the plan of a runtime Team by key (ADR-0198). It
	// answers only for a key an active runtime Team holds, and then a static
	// plan left for that key never applies. Nil = only static plans.
	Runtime func(team string) (plan.TeamPlan, bool)
	Log     *slog.Logger
	// Forges publishes findings to the pull request (ADR-0011). Keyed by
	// forge id, matching the Work Target's Forge. Nil or missing = findings
	// stay in the database and the run is otherwise unaffected.
	Forges map[string]provider.ForgeProvider
	// DefaultForge resolves a Target that names no forge, which is what
	// pkg/work.Target documents ("empty = the default forge") and what every
	// routing rule that omits `forge:` produces. It is the id an operator
	// configured, never an inference from len(Forges) — with two forges
	// registered, guessing would post an internal review onto whichever
	// instance happened to answer.
	DefaultForge string
	// ForgeURLs are the web roots of the configured forges. A pull request an
	// agent names for a Work Item without a Target is shown to people only
	// when it is on one of them.
	ForgeURLs []string
	// ReworkCaps is each Team's cap on re-queues by requests for changes per
	// Work Item (F-36). Nil applies work.DefaultMaxReworks to every Team.
	ReworkCaps store.ReworkCaps
	// SentBackByReview reports whether a review of a pull request, with
	// comments or a request for changes, puts a Team's agents to work again.
	// Nil means none.
	SentBackByReview func(team string) bool
	// Trackers asks a person to merge when a Shift closes. Keyed by provider
	// name, matching the Work Item's. Nil = no write-back.
	Trackers map[string]provider.TrackerProvider
	// Uniform gives a team with NO configured plan a synthesized one-writer
	// plan, so every queued item gets a Shift and "what is happening with
	// this item" has one answer instead of two.
	//
	// This is the one setting that changes behaviour for teams nobody
	// reconfigured, which is why it is a switch: PLOEG_SHIFTS_UNIFORM=false
	// restores the pre-Shift dispatch path without a rollback or a redeploy
	// of anything but ploegd.
	Uniform bool
	// UsageReport publishes the per-Shift usage and evidence report on the
	// pull request (PLOEG_USAGE_REPORT). Default on; false is the kill switch
	// and the report path does nothing else.
	UsageReport bool
	// TrackerDoneOnMerge says a merge marks the tracker item done
	// (PLOEG_TRACKER_DONE_ON_MERGE, ReviewWatch.MarkTrackerDone), so the
	// tracker comment of a finished Shift can say so.
	TrackerDoneOnMerge bool
	// Versions withdraws the other versions of a task once a person merged
	// one of them (ADR-0215). Nil leaves it to the sweep.
	Versions VersionSettler
	// OutcomeNotes records a pull request a person merged or closed during a
	// Shift as a repository-level note, as ReviewWatch.OutcomeNotes does for
	// one in review.
	OutcomeNotes bool
	// ReportLinks are the optional link templates the usage report offers
	// (PLOEG_REPORT_*_URL). None configured omits the links section and the
	// rest of the report still renders.
	ReportLinks ReportLinks
	// TrackerRecheck is how often the sweep re-reads the tracker task of one
	// stopped Work Item (needs_human, awaiting_review) to settle it when the
	// task was closed. Zero means DefaultTrackerRecheck.
	TrackerRecheck time.Duration
	// CIWaits is how long a Shift waits for the forge's CI on its pull
	// request's head, per route (ADR-0119). A route without an entry waits
	// DefaultCIWaitTimeout.
	CIWaits CIWaits
	// StartsCI lets Ploeg start CI that never started with its own account on
	// the forge. That CI runs code an agent wrote with what that account may
	// read, so it is off unless the deployment turns it on.
	StartsCI bool
	// ChangeProofWait is how long a Shift waits for the CI job that shows the
	// change before a person is asked without it (ADR-0217). Zero means
	// DefaultChangeProofWait.
	ChangeProofWait time.Duration
	// Selections resolves the Harness and model each Role's Runs store
	// (ADR-0098, ADR-0103). Nil stores neither.
	Selections RoleSelections
	// Premise runs the premise check of the Teams in PremiseModels before
	// their first Shift opens (ADR-0123). Nil = no check.
	Premise PremiseChecker
	// PremiseModels maps a Team that opted in to the gateway model its
	// premise check calls.
	PremiseModels map[string]string
	// HoldDependencies holds a queued Work Item's first Shift while a
	// tracker item it waits for is not done (ADR-0123).
	HoldDependencies bool
	// DependencyRecheck is how often a held Work Item's tracker is read
	// again. Zero means DefaultDependencyRecheck.
	DependencyRecheck time.Duration

	// retryWaits remembers, per Shift, the number of failed attempts a wait
	// was announced for, so a sweep neither logs it nor publishes its Round
	// again. A restart forgets it, which costs one repeated look.
	retryWaits sync.Map
}

// RoleSelections is what a Role of a team may run and call.
type RoleSelections interface {
	RoleSelection(team, role string) store.RoleSelection
}

func (e *Engine) selection(team, role string) store.RoleSelection {
	if e.Selections == nil {
		return store.RoleSelection{}
	}
	return e.Selections.RoleSelection(team, role)
}

// DefaultTrackerRecheck is the per-item interval between tracker re-reads of
// a stopped Work Item when Engine.TrackerRecheck is zero.
const DefaultTrackerRecheck = 15 * time.Minute

const (
	trackerRecheckBatch   = 20
	trackerRecheckTimeout = 10 * time.Second
)

// EnsureShift opens a Shift for a queued Work Item of a planned team, then
// evaluates it so the first Round materialises. Idempotent: an existing live
// Shift is left alone, and the shifts_one_live_per_item index settles the
// race two openers can still run into.
func (e *Engine) EnsureShift(ctx context.Context, workItemID int64, item work.WorkItem) error {
	return e.ensureShift(ctx, workItemID, item, nil)
}

// ensureShift is EnsureShift. A non-nil sweep allows premise checks; the
// fast path leaves them to the next sweep.
func (e *Engine) ensureShift(ctx context.Context, workItemID int64, item work.WorkItem, sweep *sweepAllowance) error {
	tp, planned, _ := e.planForItem(item.Team, item.ReadsOnly(), item.Kind)
	if !planned {
		return nil
	}
	live, err := e.Store.LiveShiftForItem(ctx, workItemID)
	if err != nil {
		return err
	}
	if live == nil {
		admitted, err := e.admit(ctx, workItemID, item, sweep)
		if err != nil || !admitted {
			return err
		}
		branch, err := e.Store.WorkBranch(ctx, workItemID, item)
		if err != nil {
			return err
		}
		_, err = e.Store.OpenShift(ctx, workItemID, item.Team, branch, float64(tp.Pool))
		if err != nil {
			// Unique-index violation = someone else opened it between our read
			// and our insert. That is the race behaving correctly; re-read.
			live, rerr := e.Store.LiveShiftForItem(ctx, workItemID)
			if rerr != nil || live == nil {
				return fmt.Errorf("open shift: %w", err)
			}
		}
		e.Log.Info("shift opened", "work_item", workItemID, "team", item.Team,
			"pool", float64(tp.Pool), "rounds", len(tp.Rounds))
		if err == nil && !item.OwnWork {
			e.markStarted(ctx, workItemID, item)
		}
	}
	return e.EvaluateItem(ctx, workItemID)
}

// markStarted tells the item's tracker that a Shift opened on it: a tracker
// that maps the active state moves the item to its started status, and when
// the deployment names where a Work Item is followed (ReportLinks.WorkItem)
// the item gets a comment with that link, so a person can open the work from
// the card instead of hearing nothing until the Shift closes. A version moves
// the task it is a version of and says nothing. A failed write is logged; the
// Shift goes on.
func (e *Engine) markStarted(ctx context.Context, workItemID int64, item work.WorkItem) {
	if item.VersionOf != "" {
		e.moveTaskToStarted(ctx, item)
		return
	}
	tp, ok := e.Trackers[item.Provider]
	if !ok || item.ExternalID == "" {
		return
	}
	e.moveToStarted(ctx, tp, item)
	body, ok := startedMessage(item.Team, workItemLink(e.ReportLinks, workItemID))
	if !ok {
		return
	}
	if err := tp.Comment(ctx, item.ExternalID, body); err != nil {
		e.Log.Warn("tracker comment failed; the Shift goes on", "external_id", item.ExternalID, "work_item", workItemID, "err", err)
	}
}

// moveTaskToStarted moves the tracker task of a Work Item an agent works on
// again to its started status: its own task, or that of the first version.
func (e *Engine) moveTaskToStarted(ctx context.Context, item work.WorkItem) {
	task, err := toldAbout(ctx, e.Store, item)
	if err != nil {
		e.Log.Warn("tracker status not written: first version read failed; the Shift goes on", "version_of", item.VersionOf, "err", err)
		return
	}
	if tp, ok := e.Trackers[task.Provider]; ok && task.ExternalID != "" {
		e.moveToStarted(ctx, tp, task)
	}
}

func (e *Engine) moveToStarted(ctx context.Context, tp provider.TrackerProvider, item work.WorkItem) {
	if err := tp.SetStatus(ctx, item.ExternalID, work.StateActive); err != nil {
		e.Log.Warn("tracker status write failed; the Shift goes on", "external_id", item.ExternalID, "state", string(work.StateActive), "err", err)
	}
}

// PlanRoles lists the distinct Roles of the team's plan in plan order, the
// one unnamed Role of a synthesized plan; false when the team gets no Shift.
func (e *Engine) PlanRoles(team string) ([]string, bool) {
	tp, ok, _ := e.planFor(team)
	if !ok {
		return nil, false
	}
	var roles []string
	for _, round := range tp.Rounds {
		for _, role := range round.Roles {
			if !slices.Contains(roles, role.Name) {
				roles = append(roles, role.Name)
			}
		}
	}
	return roles, true
}

// PlanFacts are the Roles of the team's plan in plan order, each once, with
// the first Round it works in.
func (e *Engine) PlanFacts(team string) []plan.RoleFacts {
	tp, ok, _ := e.planFor(team)
	if !ok {
		return nil
	}
	return tp.RoleFacts()
}

// Dispatches reports whether a queued Work Item of team gets a Shift: the team
// has a plan, or uniform dispatch synthesizes one.
func (e *Engine) Dispatches(team string) bool {
	_, ok, _ := e.planFor(team)
	return ok
}

// planFor resolves a team's plan, synthesizing one when Uniform is set and
// the team has none.
//
// A synthesized plan is one Round with one writing Role, no name and no cap:
// exactly the engagement the pre-Shift path always was, now expressed as a
// Shift so that EVERY item has one. That is what makes the Shift the single
// answer to "what is happening with this item" — a bookkeeping change, not a
// behavioural one.
//
// The Role's name is empty on purpose. It makes the synthesized Run claimable
// by a role-less worker, which is what every plan-less team's pod still is,
// so no chart change is needed to adopt this. The pool is zero, which
// ClaimRole reads as unmetered, so the worker keeps minting against its env
// budget exactly as before.
// The second result reports whether the team is in scope at all; the third
// reports whether the plan was SYNTHESIZED, which decides how its Shift ends
// (see close).
func (e *Engine) planFor(team string) (tp plan.TeamPlan, ok, synthesized bool) {
	if e.Runtime != nil {
		if tp, ok := e.Runtime(team); ok {
			return tp, true, false
		}
	}
	if tp, ok := e.Plans[team]; ok {
		return tp, true, false
	}
	if !e.Uniform {
		return plan.TeamPlan{}, false, false
	}
	return plan.TeamPlan{
		Rounds: []plan.Round{{Roles: []plan.Role{{Writes: true}}}},
	}, true, true
}

// planForItem is planFor, except that a Work Item whose pull request somebody
// else writes (readsOnly: ADR-0109, ADR-0227) gets only the reading Roles of
// its Team's review Round: nothing may write to that pull request's branch,
// and no verdict re-opens a writer. A Team whose plan has no such Round cannot
// read, and the item is not planned. A prepare_repository Work Item runs no
// fix round (ADR-0194).
func (e *Engine) planForItem(team string, readsOnly bool, kind work.Kind) (tp plan.TeamPlan, ok, synthesized bool) {
	tp, ok, synthesized = e.planFor(team)
	if !ok || !readsOnly {
		return withoutFixRounds(tp, kind), ok, synthesized
	}
	review, found := tp.ReviewOnly()
	if !found {
		return plan.TeamPlan{}, false, false
	}
	return review, true, false
}

// EvaluateItem advances the live Shift on a Work Item, if any — the fast path
// the outcome handler calls. A missing live Shift is not an error: the other
// evaluator may have closed it first.
func (e *Engine) EvaluateItem(ctx context.Context, workItemID int64) error {
	si, err := e.Store.LiveShiftForItem(ctx, workItemID)
	if err != nil {
		return err
	}
	if si == nil {
		return nil
	}
	return e.evaluate(ctx, *si)
}

// evaluate is the one advancement rule. Rounds advance only when every Run in
// them has finished; the next Round comes from the plan; a stuck Run freezes
// the plan; an exhausted plan closes the Shift and asks a person to merge.
func (e *Engine) evaluate(ctx context.Context, si store.ShiftInfo) error {
	tp, planned, synthesized := e.planForItem(si.Team, si.ReadsOnly(), si.Kind)
	if !planned {
		if si.ReadsOnly() {
			return e.close(ctx, si, "no reading role in the plan",
				"team "+si.Team+" has no reading Role that is not a shadow, so nobody can read the pull request; shift closed", false, nil)
		}
		// The plan was removed while the Shift ran (or uniform dispatch was
		// switched off under it). Freezing silently would strand the item;
		// close loudly and hand it to a person.
		return e.close(ctx, si, "plan removed from configuration",
			"team "+si.Team+" no longer has a plan; shift closed", false, nil)
	}

	complete, err := e.Store.RoundComplete(ctx, si.ID)
	if err != nil {
		return err
	}
	if !complete {
		if err := e.withdrawRepairOfPassedCI(ctx, si, tp); err != nil {
			return err
		}
		if err := e.startCIDuringReview(ctx, si, tp); err != nil {
			return err
		}
		return e.fixRedCIBeforeReview(ctx, si, tp)
	}

	// A stuck Run anywhere freezes the plan (R4, shift-orchestration spec):
	// retrying cannot fix what the agent said needs a human.
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		return err
	}
	// A Shift an operator restarted past a writing Round did not run that
	// writer again (ADR-0044); the earlier Shift's delivery stands in for it,
	// at Round 0 so no per-Round rule counts it as this Shift's own.
	inherited, err := e.Store.InheritedDelivery(ctx, si.ID)
	if err != nil {
		return err
	}
	reports = append(inherited, reports...)
	// A Shift the forge CI gate holds open is evaluated again on every sweep;
	// its last Round was published the first time (ADR-0119).
	held, err := e.Store.CIHeldAt(ctx, si.ID, si.Round)
	if err != nil {
		return err
	}
	// Under uniform dispatch the Shift closes and the Work Item itself waits
	// (settleItemAfterInfraFailureTx); only a planned Round re-opens in place.
	var failed []store.FailedRun
	if !synthesized {
		if failed, err = e.Store.FailedRunsInRound(ctx, si.ID, si.Round); err != nil {
			return err
		}
	}
	waiting, waitKnown := e.awaitsRetry(si, failed)
	if !held && !waitKnown {
		// Findings reach the pull request as soon as their Round finishes, not at
		// close: a human watching the thread sees the review while the writer is
		// still working on it (ADR-0011).
		e.publishRound(ctx, si, reports, si.Round)
		// The usage report rides behind the findings: a Round just completed, so
		// its numbers and evidence moved. It publishes even when this Round
		// produced no findings.
		e.publishUsageReport(ctx, si)
	}

	if park, found := parkingRun(reports, si.Round); found {
		return e.parkForHuman(ctx, si, park, reports)
	}

	if parked, err := e.parkForTakeOver(ctx, si, reports); parked || err != nil {
		return err
	}

	if closed, err := e.closeForSettledPullRequest(ctx, si, reports); closed || err != nil {
		return err
	}

	if closed, err := e.closeForWithdrawnRequest(ctx, si, reports); closed || err != nil {
		return err
	}

	if parked, err := e.parkForQuestions(ctx, si, reports); parked || err != nil {
		return err
	}

	reports = withoutHandedOver(reports)
	if e.handOver(ctx, si, reports) {
		return nil
	}

	for _, r := range reports {
		if r.Outcome == string(work.OutcomeStuck) && !r.Shadow {
			if closed, err := e.closeForCILeftUnfixed(ctx, si, reports); closed || err != nil {
				return err
			}
			// A stuck Outcome parks the item under BOTH dispatch shapes: R4
			// says so, and it is what ReportOutcome would have done anyway.
			return e.close(ctx, si,
				fmt.Sprintf("run stuck: %s round %d", r.Role, r.Round),
				fmt.Sprintf("shift stopped: %s reported stuck in round %d — %s", r.Role, r.Round, r.Summary),
				false, reports)
		}
	}

	// A person who closes the task wants no more of it. The Run that was working
	// has finished; no further Run is paid for.
	if e.closedTask(ctx, si) != nil {
		return e.close(ctx, si, store.CloseReasonWithdrawnClosed, "the task was closed in the tracker", false, reports)
	}

	// A Run that failed re-opens its Round in place, capped: a WRITING Run
	// because the plan must not step over an unwritten branch (ADR-0019), a
	// READING Run because a review that never happened must not read as one
	// (ADR-0043).
	//
	// `failed` is the sweeper's verdict on a pod that stopped renewing, so it
	// is retryable by construction, and retrying is what R2 promises: a node
	// eviction should not need a person.
	// Planned Shifts only. Under uniform dispatch a single-writer Shift
	// already does the right thing: the plan exhausts, close() settles by the
	// run's own Outcome, and `failed` maps to queued — the attempt-capped
	// requeue R5 requires. There is no later Round there to step over.
	if !synthesized {
		if waiting {
			return nil
		}
		handled, err := e.retryFailedRuns(ctx, si, failed, reports)
		if err != nil || handled {
			return err
		}
		writer, found, err := e.nothingToReview(ctx, si, tp, reports)
		if err != nil {
			return err
		}
		if found {
			return e.closeUnchanged(ctx, si, writer, reports)
		}
		if closed, err := e.closeForCILeftUnfixed(ctx, si, reports); closed || err != nil {
			return err
		}
	}

	// The plan's next Round, or the end of the plan. si.Round counts opened
	// Rounds, so it doubles as the index of the next one.
	var next plan.Round
	if si.Round < len(tp.Rounds) {
		next = tp.Rounds[si.Round]
	} else {
		// Past the plan: the review loop decides whether anything more runs.
		loopRound, reason, ok := e.nextFixRound(ctx, si, tp, reports)
		if !ok {
			reports, reason, message, err := e.planEnding(ctx, si, reports, reason)
			if err != nil {
				return err
			}
			if synthesized {
				message = planlessCloseMessage(message, reports)
			}
			if settleState(si, reason, synthesized, reports) == work.StateAwaitingReview && si.Origin != work.OriginPullRequest {
				if handled, err := e.gateOnForgeCI(ctx, si, tp, reports); err != nil || handled {
					return err
				}
				if wait, err := e.showChange(ctx, si, reports); err != nil || wait {
					return err
				}
			}
			return e.close(ctx, si, reason, message, synthesized, reports)
		}
		next = loopRound
		if held, err := e.addRedCIToRequestedChanges(ctx, si, next, reports); err != nil || held {
			return err
		}
	}
	round, err := e.Store.OpenRound(ctx, si.ID, si.Round, e.storeRoles(si.Team, next))
	if err != nil {
		// The CAS lost to the other evaluator, or the Shift closed under us.
		// Both mean somebody else did the job; log at debug fidelity and move on.
		e.Log.Debug("round open skipped", "shift", si.ID, "from_round", si.Round, "err", err)
		return nil
	}
	e.Log.Info("round opened", "shift", si.ID, "work_item", si.WorkItemID,
		"team", si.Team, "round", round, "roles", len(next.Roles))
	return nil
}

// storeRoles converts a plan Round's roles into the store's claim shape.
func (e *Engine) storeRoles(team string, r plan.Round) []store.Role {
	out := make([]store.Role, 0, len(r.Roles))
	for _, role := range r.Roles {
		out = append(out, store.Role{Name: role.Name, Writes: role.Writes, Cap: role.CapUSD(), Shadow: role.Shadow,
			Selection: e.selection(team, role.Name)})
	}
	return out
}

// planEnding is why a Shift whose plan is over closes with reason, in the words
// a person reads, and its reports with the pull request that already stood.
func (e *Engine) planEnding(ctx context.Context, si store.ShiftInfo, reports []store.RunReport, reason string) (all []store.RunReport, closeReason, message string, err error) {
	standing, err := e.standingPullRequest(ctx, si, reports)
	if err != nil {
		return nil, "", "", err
	}
	reports = append(standing, reports...)
	message = closeMessage(reason)
	if missing, found := missingReview(reports); found && reason == reasonPlanExhausted {
		reason, message = reasonReviewFailed, missing.message()
	} else if silent := noVerdictMessage(reports); silent != "" && reason == reasonPlanExhausted {
		message = silent
	}
	if checksHoldBackReview(reports) {
		reason, message = checksCloseReason(reason, message, reports)
	}
	return reports, reason, message, nil
}

// close ends a Shift and moves its Work Item — the engine owns that
// transition for Shift runs (design.md D3), and it happens exactly once
// thanks to CloseShiftAndSettle's idempotency.
//
// Where the item lands depends on whose plan it was. A CONFIGURED plan that
// completes or is approved with a pull request lands at awaiting_review; any
// other close parks at needs_human (shift-orchestration spec).
//
// A SYNTHESIZED plan — uniform dispatch giving a plan-less team a Shift —
// takes the outcome-derived state instead, which is exactly what
// ReportOutcome writes for the same outcome.
//
// Neither reaches awaiting_review while the pull request's checks did not
// pass on its pushed commit (ADR-0070); evaluate holds back the close until
// the forge's CI passed on its head (ADR-0119).
func (e *Engine) close(ctx context.Context, si store.ShiftInfo, closeReason, humanReason string,
	synthesized bool, reports []store.RunReport) error {
	closed, settled, err := e.closeAndSettle(ctx, si, closeReason, humanReason, synthesized, reports)
	if err != nil {
		return err
	}
	if !closed {
		e.Log.Debug("shift close skipped: already closed or in another round", "shift", si.ID, "work_item", si.WorkItemID,
			"item_state", string(settled))
		return nil
	}
	e.Log.Info("shift closed", "shift", si.ID, "work_item", si.WorkItemID,
		"team", si.Team, "reason", closeReason, "item_state", string(settled))
	if closeReason == reasonCredentialLeak && !si.ReadsOnly() {
		e.closeLeakedPullRequests(ctx, si, reports)
	}
	// After the state is durable, never before: a tracker outage must not be
	// able to leave a Shift open or an item un-transitioned.
	//
	// Every TERMINAL settle notifies, not just needs_human. The blackboard
	// spec's "a person is asked to merge" says a Shift closing without a
	// further Round writes back — it does not say "only when it went badly".
	// Gating on needs_human meant the happy path (a plan-less team's
	// pr_opened settles done) told the board nothing at all: the pull request
	// existed and nobody was informed.
	//
	// Returning early on a lost close keeps it to one comment when the outcome
	// fast-path and the sweeper both conclude the same Shift is over. The
	// notify decision lives HERE, not inside CloseShiftAndSettle, so that cancellation
	// (backlog #8) can close a Shift WITHOUT notifying — a human who
	// unassigned a ticket does not need to be told Ploeg finished it.
	if work.Terminal(settled) && e.settleClosedTask(ctx, si) {
		e.publishUsageReport(ctx, si)
		return nil
	}
	if si.OwnWork && e.startHandedOver(ctx, si) {
		return nil
	}
	if settled == work.StateAwaitingReview && !si.OwnWork {
		if e.remandForReview(ctx, si.WorkItemID) {
			return nil
		}
		e.askForReviewAgain(ctx, si, reports)
	}
	if work.Terminal(settled) {
		var budget *store.ShiftLedger
		if budgetExhausted(closeReason) {
			if l, err := e.Store.Ledger(ctx, si.ID); err != nil {
				e.Log.Error("budget notice: ledger read failed", "shift", si.ID, "err", err)
			} else {
				budget = &l
			}
		}
		var questions []harness.BriefedQuestion
		if closeReason == reasonQuestionForPerson {
			if questions, err = e.Store.QuestionsForPerson(ctx, si.WorkItemID, si.ID, si.Round); err != nil {
				e.Log.Error("question notice: questions read failed", "shift", si.ID, "err", err)
			}
		}
		if !si.OwnWork || settled == work.StateDone {
			e.notifyTracker(ctx, si, settled, closeReason, humanReason, budget, questions)
		}
		if budget != nil {
			e.publishNotice(ctx, si, "budget notice", budgetComment(*budget))
		}
		if len(questions) > 0 {
			e.publishNotice(ctx, si, "question notice", questionsComment(questions))
		}
		// The Shift is over, so its totals are final enough to show. The report
		// loads its own reports: this branch's `reports` may be nil (a floor
		// close passes nil), and the evidence section degrades to "not
		// recorded" when there are none.
		e.publishUsageReport(ctx, si)
	}
	return nil
}

func (e *Engine) closeAndSettle(ctx context.Context, si store.ShiftInfo, closeReason, humanReason string,
	synthesized bool, reports []store.RunReport) (closed bool, settled work.State, err error) {
	next := settleState(si, closeReason, synthesized, reports)
	if last, ok := lastReportedRun(reports); ok && next == work.StateQueued && failedOnInfrastructure(last) {
		return e.Store.CloseShiftAfterInfraFailure(ctx, si.ID, si.Round, closeReason, humanReason)
	}
	return e.Store.CloseShiftAndSettle(ctx, si.ID, si.Round, closeReason, next, humanReason)
}

// settleState is the state close moves the Work Item to.
func settleState(si store.ShiftInfo, closeReason string, synthesized bool, reports []store.RunReport) work.State {
	next := work.StateNeedsHuman
	if closeReason == work.CloseReasonTakenOver {
		return next
	}
	if settled, ok := settledByPerson(closeReason); ok {
		return settled
	}
	if closeReason == reasonNothingLeftToRepair {
		return work.StateDone
	}
	if closeReason == reasonRequestWithdrawn {
		return work.StateAwaitingReview
	}
	if si.Kind == work.KindPrepareRepository {
		reports = verdictsRecordedOnly(reports)
	}
	if synthesized {
		if last, ok := lastReportedRun(reports); ok {
			next = work.StateForOutcome(work.Outcome(last.Outcome))
		}
	} else if readyForReview(closeReason, reports) || (si.Origin == work.OriginPullRequest && readingPublished(closeReason, reports)) {
		next = work.StateAwaitingReview
	}
	if next == work.StateAwaitingReview && checksHoldBackReview(reports) {
		next = work.StateNeedsHuman
	}
	if si.Silent {
		switch closeReason {
		case reasonApproved, reasonPlanExhausted:
			return work.StateDone
		case reasonReviewFailed:
			return work.StateNeedsHuman
		}
	}
	return next
}

func (e *Engine) remandForReview(ctx context.Context, workItemID int64) bool {
	requeued, err := e.Store.RequeueForPendingReview(ctx, workItemID, e.ReworkCaps)
	if err != nil {
		e.Log.Error("review remand failed", "work_item", workItemID, "err", err)
		return false
	}
	if !requeued {
		return false
	}
	item, err := e.Store.WorkItem(ctx, workItemID)
	if err != nil {
		e.Log.Error("review remand: work item read failed; sweeper will open the shift", "work_item", workItemID, "err", err)
		return true
	}
	e.Log.Info("work item queued again for a pending review", "work_item", workItemID, "team", item.Team)
	if err := e.EnsureShift(ctx, workItemID, item); err != nil {
		e.Log.Error("review remand: shift open failed; sweeper will repair", "work_item", workItemID, "err", err)
	}
	return true
}

// readyForReview reports whether a configured plan closed with a pull request
// a person can review: its reviewer approved, or it ran to completion, with or
// without an agent review, without the last review asking for changes, and a
// writer opened or updated it. A writer whose stored delivery record did not
// observe that delivery does not count (ADR-0059).
func readyForReview(closeReason string, reports []store.RunReport) bool {
	if closeReason != reasonApproved && closeReason != reasonPlanExhausted && closeReason != reasonReviewFailed {
		return false
	}
	if closeReason != reasonApproved && lastReviewRequestsChanges(reports) {
		return false
	}
	for _, r := range reports {
		if r.Writes && work.Outcome(r.Outcome).AssertsDelivery() && (r.Delivery == nil || r.Delivery.Observed.Delivered()) {
			return true
		}
	}
	return false
}

// readingPublished reports whether a Shift that reads someone else's
// pull request (ADR-0109) ended with the pull request still waiting for a
// person: its readers finished, or failed without a review, and the acting
// reader did not say a merge as it stands would break the repository. There
// is no writer to look for, because nothing of Ploeg's writes to that pull
// request.
func readingPublished(closeReason string, reports []store.RunReport) bool {
	if closeReason != reasonApproved && closeReason != reasonPlanExhausted && closeReason != reasonReviewFailed {
		return false
	}
	return !lastReviewRequestsChanges(reports)
}

// lastReviewRequestsChanges reports whether the last reading Run after the
// last writing Run asked for changes. A reader that ran before the last
// writer never saw its pull request.
func lastReviewRequestsChanges(reports []store.RunReport) bool {
	last := lastReview(reports)
	return last != nil && last.Verdict == harness.VerdictRequestChanges
}

// lastReview is the last reading Run that reported after the last writing
// Run, and nil when none did.
func lastReview(reports []store.RunReport) *store.RunReport {
	for i := len(reports) - 1; i >= 0; i-- {
		if reports[i].Writes {
			return nil
		}
		if reports[i].Outcome != "" && !reports[i].Shadow {
			return &reports[i]
		}
	}
	return nil
}

// lastReportedRun is the last Run of the Shift that reported an Outcome — what
// a single-writer Shift's whole engagement amounts to.
func lastReportedRun(reports []store.RunReport) (store.RunReport, bool) {
	for i := len(reports) - 1; i >= 0; i-- {
		if reports[i].Outcome != "" {
			return reports[i], true
		}
	}
	return store.RunReport{}, false
}

func failedOnInfrastructure(r store.RunReport) bool {
	return r.Outcome == string(work.OutcomeFailed) && work.FailureReason(r.FailureReason).IsInfra()
}

// planlessCloseMessage is message, or what failed when a plan-less Team's
// single Run did: that Shift is over with nothing for a person to review.
func planlessCloseMessage(message string, reports []store.RunReport) string {
	last, ok := lastReportedRun(reports)
	switch {
	case ok && failedOnInfrastructure(last):
		return "the last run failed on the platform and not on the work: look at the forge, the model gateway and the cluster, not at the ticket"
	case ok && last.Outcome == string(work.OutcomeFailed):
		return "the last run failed before it finished the work: a person should look at why"
	default:
		return message
	}
}

// EvaluateAll is the sweeper's repair pass: open the Shifts crashes left
// unopened, advance the Rounds crashes left unadvanced, park the pools that
// ran dry. Errors are logged, never returned — one broken Shift must not
// stall the sweep of the rest (R2).
func (e *Engine) EvaluateAll(ctx context.Context) {
	e.settleClosedInTracker(ctx)

	if err := e.Store.HoldForConnections(ctx); err != nil {
		e.Log.Error("shift sweep: hold for broken connections failed", "err", err)
	}

	if e.Selections != nil {
		changed, err := e.Store.ReselectWaitingRuns(ctx, e.selection)
		if err != nil {
			e.Log.Error("shift sweep: moving waiting Runs to their Role's Harness and model failed", "err", err)
		} else if changed > 0 {
			e.Log.Info("moved waiting Runs to the Harness and model their Role uses now", "runs", changed)
		}
	}

	// Queued items with no live Shift: the crash window between
	// IngestAssigned committing and EnsureShift running. Asked of the
	// database rather than iterated per configured team, so uniform dispatch
	// repairs items of teams that have no plan too. EnsureShift itself
	// decides whether a given team is in scope.
	ids, err := e.Store.QueuedWithoutShift(ctx)
	if err != nil {
		e.Log.Error("shift sweep: queued-without-shift read failed", "err", err)
	}
	sweep := &sweepAllowance{premiseChecks: premiseChecksPerSweep}
	for _, id := range ids {
		item, err := e.Store.WorkItem(ctx, id)
		if err != nil {
			e.Log.Error("shift sweep: work item read failed", "work_item", id, "err", err)
			continue
		}
		if err := e.ensureShift(ctx, id, item, sweep); err != nil {
			e.Log.Error("shift sweep: ensure failed", "work_item", id, "err", err)
		}
	}

	// Live Shifts whose evaluation was lost.
	shifts, err := e.Store.LiveShifts(ctx)
	if err != nil {
		e.Log.Error("shift sweep: live shifts read failed", "err", err)
		return
	}
	for _, si := range shifts {
		if err := e.evaluate(ctx, si); err != nil {
			e.Log.Error("shift sweep: evaluate failed", "shift", si.ID, "err", err)
		}
	}

	// Pools that can no longer fund their pending work: park, don't retry —
	// retrying cannot fix running out of money (shift-orchestration spec).
	broke, err := e.Store.ShiftsBelowFloor(ctx, unsettledHoldPatience)
	if err != nil {
		e.Log.Error("shift sweep: floor read failed", "err", err)
		return
	}
	for _, b := range broke {
		reason, kind := floorCloseReason(b)
		si, err := e.Store.ShiftInfoByID(ctx, b.ShiftID)
		if err != nil {
			e.Log.Error("shift sweep: shift read failed", "shift", b.ShiftID, "err", err)
			continue
		}
		si.Round = b.Round
		// Always needs_human: running out of money is never retryable, under
		// either dispatch shape (shift-orchestration spec).
		if err := e.close(ctx, si, reason, closeMessage(kind), false, nil); err != nil {
			e.Log.Error("shift sweep: park failed", "shift", b.ShiftID, "err", err)
		}
	}
}

func (e *Engine) settleClosedInTracker(ctx context.Context) {
	if len(e.Trackers) == 0 {
		return
	}
	providers := make([]string, 0, len(e.Trackers))
	for name := range e.Trackers {
		providers = append(providers, name)
	}
	every := e.TrackerRecheck
	if every <= 0 {
		every = DefaultTrackerRecheck
	}
	due, err := e.Store.ClaimStoppedTrackerChecks(ctx, providers, every, trackerRecheckBatch)
	if err != nil {
		e.Log.Error("shift sweep: stopped tracker items read failed", "err", err)
		return
	}
	for _, d := range due {
		tp, ok := e.Trackers[d.Provider]
		if !ok {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, trackerRecheckTimeout)
		item, err := tp.FetchItem(readCtx, d.ExternalID)
		cancel()
		if err != nil {
			e.Log.Warn("shift sweep: tracker task read failed", "work_item", d.WorkItemID, "provider", d.Provider, "err", err)
			continue
		}
		if !item.Closed {
			continue
		}
		given, err := e.Store.GivenToPloegAfter(ctx, d.WorkItemID, item.ClosedAt)
		if err != nil {
			e.Log.Error("shift sweep: hand-over read failed", "work_item", d.WorkItemID, "err", err)
			continue
		}
		if given {
			continue
		}
		wd, err := e.Store.SettleClosedInTracker(ctx, d.WorkItemID, "sweep:"+d.Provider)
		if err != nil {
			e.Log.Error("shift sweep: closed tracker task settle failed", "work_item", d.WorkItemID, "err", err)
			continue
		}
		if wd.Withdrawn {
			e.Log.Info("work item settled: its task was closed in the tracker", "work_item", d.WorkItemID, "provider", d.Provider)
		}
	}
}

const unsettledHoldPatience = 24 * time.Hour

func floorCloseReason(b store.ShiftLedgerEntry) (reason, kind string) {
	if b.SettlementCouldFund() {
		return fmt.Sprintf("%s: pool %.2f, spent %.2f, held %.2f",
			reasonPoolHeld, b.Ledger.Budget, b.Ledger.Spent, b.Unsettled), reasonPoolHeld
	}
	return fmt.Sprintf("%s: pool %.2f, spent %.2f, reserved %.2f",
		reasonPoolExhausted, b.Ledger.Budget, b.Ledger.Spent, b.Ledger.Reserved), reasonPoolExhausted
}
