package shiftengine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/forgefacts"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// The forge CI gate (ADR-0119, ADR-0189). A Shift that would hand its pull
// request to a person waits until the forge's CI on the pull request's head
// passed. The wait does not block anything: the Shift stays open, and the
// sweeper's next evaluation reads the CI again. A red check the change caused
// opens a fix round once the other checks ended too; a cancelled one, or one
// that also fails on the base commit, is not the writer's to fix and gets one
// re-run before a person is asked. A forge that cannot re-run CI waits for
// someone to re-run a cancelled check in the forge instead.

// DefaultCIWaitTimeout is how long a Shift waits for the forge's CI when its
// route sets no ci.waitTimeout.
const DefaultCIWaitTimeout = 60 * time.Minute

// CIWaits maps a route, as CIRoute names it, to how long a Shift on it waits
// for the forge's CI.
type CIWaits map[string]time.Duration

// CIRoute names the route of a repository on a forge instance. forge is the
// instance id as the routing configuration writes it, empty for the
// deployment's default forge.
func CIRoute(forge, repo string) string {
	return strings.ToLower(strings.TrimSpace(forge)) + " " + strings.ToLower(strings.TrimSpace(repo))
}

func (w CIWaits) timeout(t work.Target) time.Duration {
	if d, ok := w[CIRoute(t.Forge, t.Owner+"/"+t.Repo)]; ok && d > 0 {
		return d
	}
	return DefaultCIWaitTimeout
}

type ciVerdict int

const (
	ciGreen ciVerdict = iota
	ciPending
	ciWritersToFix
	ciNotWritersToFix
)

// excusedCheck is a failing check that is not the writer's to fix, and why.
type excusedCheck struct {
	check provider.CommitCheck
	why   string
}

// ciReading is the forge's CI on one pull request head, sorted by cause.
type ciReading struct {
	verdict ciVerdict
	headSHA string
	pending []provider.CommitCheck
	failing []provider.CommitCheck
	excused []excusedCheck
}

// unreported are the checks whose failure a fix round would still have to
// repair: those that run and are not allowed to fail.
func (r ciReading) unreported() []provider.CommitCheck {
	return slices.DeleteFunc(slices.Clone(r.pending), func(c provider.CommitCheck) bool { return c.AllowedToFail })
}

// readForgeCI reads the head of pull request pr from the forge, never from an
// agent (ADR-0059), and sorts its CI. A pull request that is no longer open
// reads green: the review watch settles it.
func readForgeCI(ctx context.Context, fp provider.ForgeProvider, repo string, pr int) (ciReading, error) {
	facts, err := fp.PullRequestFacts(ctx, repo, pr)
	if err != nil {
		return ciReading{}, fmt.Errorf("pull request facts: %w", err)
	}
	if facts.State != provider.PullRequestOpen {
		return ciReading{verdict: ciGreen, headSHA: facts.HeadSHA}, nil
	}
	head, err := forgefacts.CI(ctx, fp, repo, facts.HeadSHA)
	if err != nil {
		return ciReading{headSHA: facts.HeadSHA}, fmt.Errorf("commit status of the head: %w", err)
	}
	return sortForgeCI(ctx, fp, repo, pr, facts, head)
}

// sortForgeCI sorts head, the CI read at facts.HeadSHA, by cause. The base
// commit is read only when a check failed that the provider did not mark
// cancelled. CI that never started, or that its runner ended, is the writer's
// to fix only when the pull request changes the CI configuration, which can
// name a file or an image that does not exist. Otherwise the forge refused the
// account that pushed or the runner fell over, and an agent could only make CI
// pass by taking away what the repository checks.
func sortForgeCI(ctx context.Context, fp provider.ForgeProvider, repo string, pr int, facts provider.PullRequestFacts, head *provider.CommitStatus) (ciReading, error) {
	r := ciReading{headSHA: facts.HeadSHA}
	if head == nil || head.State == provider.CommitSuccess {
		return r, nil
	}
	failingOnBase, err := baseFailures(ctx, fp, repo, facts, head)
	if err != nil {
		return r, err
	}
	configurationKept, err := sameCIConfiguration(ctx, fp, repo, pr, head)
	if err != nil {
		return r, err
	}
	for _, c := range head.Checks {
		switch {
		case c.State == provider.CommitPending:
			r.pending = append(r.pending, c)
		case c.Failed() && c.Cancelled:
			r.excused = append(r.excused, excusedCheck{check: c, why: "the forge reports it cancelled"})
		case c.Failed() && c.NeverStarted && configurationKept:
			r.excused = append(r.excused, excusedCheck{check: c, why: "it never started and the pull request does not change the CI configuration"})
		case c.Failed() && c.LostByRunner && configurationKept:
			r.excused = append(r.excused, excusedCheck{check: c, why: "the forge or its runner ended it, not its own commands"})
		case c.Failed() && failingOnBase[c.Context]:
			r.excused = append(r.excused, excusedCheck{check: c, why: "it also fails on the base commit"})
		case c.Failed():
			r.failing = append(r.failing, c)
		}
	}
	switch {
	case len(r.failing) > 0:
		r.verdict = ciWritersToFix
	case len(r.pending) > 0, head.State == provider.CommitPending && len(r.excused) == 0:
		r.verdict = ciPending
	default:
		r.verdict = ciNotWritersToFix
	}
	return r, nil
}

func baseFailures(ctx context.Context, fp provider.ForgeProvider, repo string, facts provider.PullRequestFacts, head *provider.CommitStatus) (map[string]bool, error) {
	suspect := false
	for _, c := range head.Checks {
		suspect = suspect || (c.Failed() && !c.Cancelled)
	}
	if !suspect || facts.BaseSHA == "" || strings.EqualFold(facts.BaseSHA, facts.HeadSHA) {
		return nil, nil
	}
	base, err := forgefacts.CI(ctx, fp, repo, facts.BaseSHA)
	if err != nil {
		return nil, fmt.Errorf("commit status of the base: %w", err)
	}
	failing := map[string]bool{}
	if base != nil {
		for _, c := range base.Checks {
			failing[c.Context] = failing[c.Context] || c.Failed()
		}
	}
	return failing, nil
}

func sameCIConfiguration(ctx context.Context, fp provider.ForgeProvider, repo string, pr int, head *provider.CommitStatus) (bool, error) {
	endedByTheForge := func(c provider.CommitCheck) bool { return c.Failed() && (c.NeverStarted || c.LostByRunner) }
	if !slices.ContainsFunc(head.Checks, endedByTheForge) {
		return false, nil
	}
	reader, can := fp.(provider.ChangedPathsReader)
	if !can {
		return false, nil
	}
	changed, err := reader.ChangedPaths(ctx, repo, pr)
	if err != nil {
		return false, fmt.Errorf("paths the pull request changes: %w", err)
	}
	return !slices.ContainsFunc(changed.Paths, changesCIConfiguration), nil
}

type ciStepKind int

const (
	ciProceed ciStepKind = iota
	ciHold
	ciFix
	ciPark
)

// ciStep is what the gate decided for one pull request head: let the Shift
// settle, hold it, hand the failing checks to the writer, or park it with a
// close reason and a message naming the checks.
type ciStep struct {
	kind    ciStepKind
	reason  string
	message string
	reading ciReading
}

// ciGate decides rules 3 to 5 of ADR-0119 for one pull request, remembering
// its wait and its one re-run per head commit under shiftID.
type ciGate struct {
	store *store.Store
	log   *slog.Logger
	// startsCI lets the gate start CI that never started with Ploeg's own
	// account on the forge.
	startsCI bool
}

func (g ciGate) decide(ctx context.Context, shiftID int64, fp provider.ForgeProvider, repo string, pr int, reading ciReading,
	readErr error, timeout time.Duration) (ciStep, error) {
	if readErr != nil {
		g.log.Warn("forge CI gate: CI unreadable; holding", "shift", shiftID, "repo", repo, "head", reading.headSHA, "err", readErr)
		return g.hold(ctx, shiftID, reading, timeout, "the forge's CI could not be read ("+readErr.Error()+")")
	}
	switch reading.verdict {
	case ciWritersToFix:
		return ciStep{kind: ciFix, reading: reading}, nil
	case ciPending:
		return g.hold(ctx, shiftID, reading, timeout, "CI is still running: "+checkList(reading.pending))
	case ciNotWritersToFix:
		return g.reRunOnce(ctx, shiftID, fp, repo, pr, reading, timeout)
	}
	return ciStep{kind: ciProceed, reading: reading}, nil
}

func (g ciGate) hold(ctx context.Context, shiftID int64, reading ciReading, timeout time.Duration, waitingFor string) (ciStep, error) {
	wait, err := g.store.WaitForCI(ctx, shiftID, reading.headSHA)
	if err != nil {
		return ciStep{}, err
	}
	if wait.Waited() < timeout {
		return ciStep{kind: ciHold, reading: reading}, nil
	}
	return ciStep{kind: ciPark, reason: reasonCINotFinished, reading: reading, message: fmt.Sprintf(
		"the forge's CI on the pull request's head did not finish within %s, so the pull request is not ready for review: %s. The pull request stays open and a person is asked to take over",
		timeout, waitingFor)}, nil
}

// awaitsOtherChecks reports whether the fix round for the failing checks of
// reading waits because others still run. The fix rounds of a Shift are
// capped, so a round that opened at the first failure would leave the next
// failures of the same commit to rounds the Shift may not have. After timeout
// the writer gets what failed until then.
func (g ciGate) awaitsOtherChecks(ctx context.Context, shiftID int64, reading ciReading, timeout time.Duration) (bool, error) {
	running := reading.unreported()
	if len(running) == 0 {
		return false, nil
	}
	wait, err := g.store.WaitForCI(ctx, shiftID, reading.headSHA)
	if err != nil || wait.Waited() >= timeout {
		return false, err
	}
	g.log.Debug("forge CI gate: the fix round waits for the other checks", "shift", shiftID, "head", reading.headSHA,
		"failing", checkList(reading.failing), "running", checkList(running))
	return true, nil
}

func (g ciGate) reRunOnce(ctx context.Context, shiftID int64, fp provider.ForgeProvider, repo string, pr int, reading ciReading, timeout time.Duration) (ciStep, error) {
	wait, err := g.store.WaitForCI(ctx, shiftID, reading.headSHA)
	if err != nil {
		return ciStep{}, err
	}
	_, forgeReRuns := fp.(provider.CIReRunner)
	awaited := reading.excused
	if !forgeReRuns {
		awaited = checksToRunAgain(reading.excused)
	}
	if wait.ReRunAt == nil {
		if g.startNeverStarted(ctx, shiftID, fp, repo, pr, reading) {
			if _, err := g.store.MarkCIReRun(ctx, shiftID, reading.headSHA); err != nil {
				return ciStep{}, err
			}
			return ciStep{kind: ciHold, reading: reading}, nil
		}
		err := provider.ReRunCI(ctx, fp, repo, reading.headSHA)
		switch {
		case err == nil:
			if _, err := g.store.MarkCIReRun(ctx, shiftID, reading.headSHA); err != nil {
				return ciStep{}, err
			}
			g.log.Info("forge CI gate: CI re-run requested", "shift", shiftID, "repo", repo, "head", reading.headSHA,
				"checks", checkNames(reading.excused))
			return ciStep{kind: ciHold, reading: reading}, nil
		case errors.Is(err, provider.ErrNoReRun) && len(awaited) > 0:
			return g.awaitReRunInForge(ctx, shiftID, fp, repo, pr, reading, awaited, timeout)
		case errors.Is(err, provider.ErrNoReRun):
			return notPassed(reading, "the forge cannot re-run CI"), nil
		}
		g.log.Warn("forge CI gate: CI re-run refused", "shift", shiftID, "repo", repo, "head", reading.headSHA, "err", err)
		return notPassed(reading, "the forge refused to re-run CI ("+err.Error()+")"), nil
	}
	reported := reportedSince(awaited, *wait.ReRunAt)
	if !reported && wait.Waited() < timeout {
		return ciStep{kind: ciHold, reading: reading}, nil
	}
	switch {
	case forgeReRuns:
		return notPassed(reading, "CI was re-run once"), nil
	case reported:
		return notPassed(reading, "CI was re-run in the forge"), nil
	}
	return notPassed(reading, fmt.Sprintf("the forge cannot re-run CI and nobody re-ran %s in the forge within %s",
		strings.Join(quoted(checkNames(awaited)), ", "), timeout)), nil
}

// startNeverStarted starts the pull request's CI with Ploeg's own account when
// all that is wrong is that it never started, which happens when the account
// that pushed may not read a file the CI configuration includes. The caller
// has established that the pull request does not change that configuration. A
// refusal is not a verdict on the change: a person can still start it.
func (g ciGate) startNeverStarted(ctx context.Context, shiftID int64, fp provider.ForgeProvider, repo string, pr int, reading ciReading) bool {
	starter, can := fp.(provider.CIStarter)
	if !g.startsCI || !can || pr <= 0 || !onlyNeverStarted(reading.excused) {
		return false
	}
	if err := starter.StartCI(ctx, repo, pr); err != nil {
		g.log.Warn("forge CI gate: could not start CI that never started; asking a person", "shift", shiftID, "repo", repo, "pr", pr,
			"head", reading.headSHA, "err", err)
		return false
	}
	g.log.Info("forge CI gate: started CI that never started", "shift", shiftID, "repo", repo, "pr", pr, "head", reading.headSHA)
	return true
}

func onlyNeverStarted(excused []excusedCheck) bool {
	somethingElse := func(e excusedCheck) bool { return !e.check.NeverStarted }
	return len(excused) > 0 && !slices.ContainsFunc(excused, somethingElse)
}

// awaitReRunInForge starts the wait for someone to run CI that was cancelled,
// lost its runner or never started again in the forge, which cannot do so on
// Ploeg's request, and says so once on the pull request.
func (g ciGate) awaitReRunInForge(ctx context.Context, shiftID int64, fp provider.ForgeProvider, repo string, pr int,
	reading ciReading, awaited []excusedCheck, timeout time.Duration) (ciStep, error) {
	started, err := g.store.MarkCIReRun(ctx, shiftID, reading.headSHA)
	if err != nil {
		return ciStep{}, err
	}
	if !started {
		return ciStep{kind: ciHold, reading: reading}, nil
	}
	g.log.Info("forge CI gate: the forge cannot re-run CI; waiting for a re-run in the forge", "shift", shiftID,
		"repo", repo, "head", reading.headSHA, "checks", checkNames(awaited), "timeout", timeout)
	if pr > 0 {
		if err := fp.Comment(ctx, repo, pr, reRunRequest(reading.headSHA, awaited, timeout)); err != nil {
			g.log.Warn("forge CI gate: re-run request not commented on the pull request", "shift", shiftID, "repo", repo, "pr", pr, "err", err)
		}
	}
	return ciStep{kind: ciHold, reading: reading}, nil
}

func reRunRequest(headSHA string, awaited []excusedCheck, timeout time.Duration) string {
	what := fmt.Sprintf("%s: %s. This forge cannot re-run CI on Ploeg's request.",
		howItEnded(awaited), untrusted.PlainText(strings.Join(quoted(checkNames(awaited)), ", ")))
	how := "Re-run it"
	if slices.ContainsFunc(awaited, func(e excusedCheck) bool { return e.check.NeverStarted }) {
		what = "never started, and this pull request does not change the CI configuration. An agent's push starts CI with that agent's own account, " +
			"which reads no other private project. When the CI configuration includes a file from one, that account cannot start it, but yours can."
		how = "Start it"
	}
	return fmt.Sprintf("Ploeg: CI on this pull request's head %s %s %s here within %s and Ploeg carries on when it passes; otherwise a person is asked to take over.",
		headSHA, what, how, timeout)
}

func howItEnded(awaited []excusedCheck) string {
	lost := func(e excusedCheck) bool { return e.check.LostByRunner }
	switch {
	case !slices.ContainsFunc(awaited, lost):
		return "was cancelled"
	case slices.ContainsFunc(awaited, func(e excusedCheck) bool { return !lost(e) }):
		return "was cancelled, or ended by the forge or its runner and not by its own commands"
	}
	return "was ended by the forge or its runner, not by its own commands"
}

func checksToRunAgain(excused []excusedCheck) []excusedCheck {
	var out []excusedCheck
	for _, e := range excused {
		if e.check.Cancelled || e.check.NeverStarted || e.check.LostByRunner {
			out = append(out, e)
		}
	}
	return out
}

func quoted(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, fmt.Sprintf("%q", n))
	}
	return out
}

func notPassed(reading ciReading, after string) ciStep {
	return ciStep{kind: ciPark, reason: reasonCINotPassed, reading: reading, message: fmt.Sprintf(
		"the forge's CI on the pull request's head did not pass and no failing check is the writer's to fix, so no fix round runs; %s. %s. The pull request stays open and a person is asked to take over",
		after, excusedList(reading.excused))}
}

// reportedSince reports whether every excused check was reported after at,
// so the result is the re-run's and not the run before it.
func reportedSince(excused []excusedCheck, at time.Time) bool {
	for _, e := range excused {
		if e.check.UpdatedAt.IsZero() || !e.check.UpdatedAt.After(at) {
			return false
		}
	}
	return true
}

type gatedPullRequest struct {
	forge  provider.ForgeProvider
	repo   string
	pr     int
	target work.Target
}

// gatedPullRequest is the Shift's pull request when its forge can report CI.
func (e *Engine) gatedPullRequest(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) (gatedPullRequest, bool, error) {
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err != nil || item.Target == nil {
		return gatedPullRequest{}, false, err
	}
	repo := item.Target.Owner + "/" + item.Target.Repo
	_, pr := pullRequest(reports, repo)
	if pr == 0 {
		return gatedPullRequest{}, false, nil
	}
	fp, skip := e.forgeOf(*item.Target)
	if _, reads := fp.(provider.CommitStatusReader); skip != "" || !reads {
		return gatedPullRequest{}, false, nil
	}
	return gatedPullRequest{forge: fp, repo: repo, pr: pr, target: *item.Target}, true, nil
}

// gateOnForgeCI holds back a Shift that would settle at awaiting_review
// until the forge's CI passed on its pull request's head. It reports whether
// it took the Shift's next step itself: held it open, opened a fix round or
// closed it. A Shift with no pull request, no resolved forge, a forge
// provider that cannot read commit statuses, or a forge that reports no
// checks is not held. A forge that can read statuses but is unreachable holds
// the Shift until the wait times out.
func (e *Engine) gateOnForgeCI(ctx context.Context, si store.ShiftInfo, tp plan.TeamPlan, reports []store.RunReport) (bool, error) {
	gated, found, err := e.gatedPullRequest(ctx, si, reports)
	if err != nil || !found {
		return false, err
	}
	fp, repo, pr := gated.forge, gated.repo, gated.pr
	reading, readErr := readForgeCI(ctx, fp, repo, pr)
	step, err := ciGate{store: e.Store, log: e.Log, startsCI: e.StartsCI}.decide(ctx, si.ID, fp, repo, pr, reading, readErr, e.CIWaits.timeout(gated.target))
	if err != nil {
		return false, err
	}
	switch step.kind {
	case ciHold:
		e.Log.Debug("forge CI gate: holding the shift", "shift", si.ID, "work_item", si.WorkItemID, "head", reading.headSHA)
		return true, e.Store.MarkCIHeld(ctx, si.ID, reading.headSHA, si.Round)
	case ciPark:
		return true, e.close(ctx, si, step.reason, step.message, false, reports)
	case ciFix:
		if si.OwnWork {
			return true, e.close(ctx, si, reasonCINotPassed, "the forge's CI failed on the pull request: "+
				checkList(step.reading.failing)+". No agent works on it, so whoever opened it can finish it", false, reports)
		}
		aPersons, err := aPersonsChange(ctx, e.Store, fp, repo, si.Branch, pr, step.reading.headSHA)
		if err != nil {
			e.Log.Warn("forge CI gate: whose change the head holds is unknown", "shift", si.ID, "head", step.reading.headSHA, "err", err)
		}
		if aPersons {
			return true, e.close(ctx, si, reasonCINotPassed, "the forge's CI failed on a commit a person pushed while the agents worked: "+
				checkList(step.reading.failing)+". No agent works on it, so whoever pushed it can finish it", false, reports)
		}
		return true, e.forgeCIFixRound(ctx, si, tp, reports, step.reading, e.CIWaits.timeout(gated.target))
	}
	return false, nil
}

// forgeCIFixRound re-opens the writing Round with the failing checks in its
// briefing, under the same pool and cap as any fix round (ADR-0017), once no
// other check runs any more. A reviewer's approval does not override it.
func (e *Engine) forgeCIFixRound(ctx context.Context, si store.ShiftInfo, tp plan.TeamPlan, reports []store.RunReport, reading ciReading, timeout time.Duration) error {
	writerIdx, hasWriter := tp.WriterRound()
	reason := reasonFixCap
	allowed := hasWriter && tp.MaxFixRounds > 0
	if allowed {
		reason, allowed = e.fixRoundBounds(ctx, si, tp)
	}
	if !allowed {
		return e.close(ctx, si, reason, ciFixLoopMessage(reason, reading.failing), false, reports)
	}
	if held, err := e.heldForOtherChecks(ctx, si, reading, timeout); err != nil || held {
		return err
	}
	if err := e.Store.RecordCIFixRound(ctx, si.ID, reading.headSHA, si.Round+1, ciFailures(reading.failing)); err != nil {
		return err
	}
	round, err := e.Store.OpenRound(ctx, si.ID, si.Round, e.storeRoles(si.Team, tp.Rounds[writerIdx]))
	if err != nil {
		e.Log.Debug("forge CI fix round open skipped", "shift", si.ID, "from_round", si.Round, "err", err)
		return nil
	}
	e.Log.Info("fix round opening: forge CI failed", "shift", si.ID, "work_item", si.WorkItemID, "round", round,
		"head", reading.headSHA, "checks", checkList(reading.failing))
	return nil
}

func (e *Engine) heldForOtherChecks(ctx context.Context, si store.ShiftInfo, reading ciReading, timeout time.Duration) (bool, error) {
	waits, err := ciGate{store: e.Store, log: e.Log}.awaitsOtherChecks(ctx, si.ID, reading, timeout)
	if err != nil || !waits {
		return false, err
	}
	return true, e.Store.MarkCIHeld(ctx, si.ID, reading.headSHA, si.Round)
}

// startCIDuringReview starts CI that never started as soon as the review of a
// commit opens, when the deployment lets Ploeg start CI. A reviewer that cannot
// run the tests otherwise sends the work back round after round for faults that
// CI names in minutes. Whether a worker claimed the review makes no difference:
// CI and the review read the same commit. The gate reads the outcome, so CI
// that cannot be read now is left to it.
func (e *Engine) startCIDuringReview(ctx context.Context, si store.ShiftInfo, tp plan.TeamPlan) error {
	if !e.StartsCI || si.ReadsOnly() || !reviewsTheWriting(si.Round, tp) {
		return nil
	}
	inherited, err := e.Store.InheritedDelivery(ctx, si.ID)
	if err != nil {
		return err
	}
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		return err
	}
	g, found, err := e.gatedPullRequest(ctx, si, append(inherited, reports...))
	if err != nil || !found {
		return err
	}
	if _, can := g.forge.(provider.CIStarter); !can {
		return nil
	}
	reading, err := readForgeCI(ctx, g.forge, g.repo, g.pr)
	if err != nil || reading.verdict != ciNotWritersToFix || !onlyNeverStarted(reading.excused) {
		e.Log.Debug("forge CI gate: no CI to start during the review", "shift", si.ID, "head", reading.headSHA, "err", err)
		return nil
	}
	_, err = ciGate{store: e.Store, log: e.Log, startsCI: e.StartsCI}.reRunOnce(ctx, si.ID, g.forge, g.repo, g.pr, reading, e.CIWaits.timeout(g.target))
	return err
}

// addRedCIToRequestedChanges hands the writer of a fix round that a review asked
// for the checks that fail on the same commit too, so that one round repairs
// both. It reports whether it holds that round because a check failed and
// others still run. CI that a person's commit broke stays theirs.
func (e *Engine) addRedCIToRequestedChanges(ctx context.Context, si store.ShiftInfo, next plan.Round, reports []store.RunReport) (held bool, err error) {
	if !slices.ContainsFunc(next.Roles, func(r plan.Role) bool { return r.Writes }) {
		return false, nil
	}
	g, found, err := e.gatedPullRequest(ctx, si, reports)
	if err != nil || !found {
		return false, err
	}
	reading, err := readForgeCI(ctx, g.forge, g.repo, g.pr)
	if err != nil || reading.verdict != ciWritersToFix {
		e.Log.Debug("forge CI gate: the fix round names no failing check", "shift", si.ID, "head", reading.headSHA, "err", err)
		return false, nil
	}
	if aPersons, err := aPersonsChange(ctx, e.Store, g.forge, g.repo, si.Branch, g.pr, reading.headSHA); err != nil || aPersons {
		e.Log.Debug("forge CI gate: the failing CI may be a person's", "shift", si.ID, "head", reading.headSHA, "err", err)
		return false, nil
	}
	if held, err := e.heldForOtherChecks(ctx, si, reading, e.CIWaits.timeout(g.target)); err != nil || held {
		return held, err
	}
	return false, e.Store.RecordCIFixRound(ctx, si.ID, reading.headSHA, si.Round+1, ciFailures(reading.failing))
}

// fixRedCIBeforeReview opens the fix round for a failing forge CI while the
// review still waits for a worker. The writer has to change that commit anyway,
// so a review of it is paid for and thrown away. A review that a worker claimed
// goes on, and so does one that waits while a check runs, whatever failed
// before: the gate reads CI again before the Shift settles.
func (e *Engine) fixRedCIBeforeReview(ctx context.Context, si store.ShiftInfo, tp plan.TeamPlan) error {
	if !reviewsTheWriting(si.Round, tp) || fixRoundsRun(si.Round, tp) >= tp.MaxFixRounds {
		return nil
	}
	unclaimed, err := e.Store.RoundUnclaimed(ctx, si.ID, si.Round)
	if err != nil || !unclaimed {
		return err
	}
	inherited, err := e.Store.InheritedDelivery(ctx, si.ID)
	if err != nil {
		return err
	}
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		return err
	}
	g, found, err := e.gatedPullRequest(ctx, si, append(inherited, reports...))
	if err != nil || !found {
		return err
	}
	reading, err := readForgeCI(ctx, g.forge, g.repo, g.pr)
	if err != nil || reading.verdict != ciWritersToFix {
		e.Log.Debug("forge CI gate: the waiting review goes on", "shift", si.ID, "head", reading.headSHA, "err", err)
		return nil
	}
	if aPersons, err := aPersonsChange(ctx, e.Store, g.forge, g.repo, si.Branch, g.pr, reading.headSHA); err != nil || aPersons {
		return err
	}
	if _, allowed := e.fixRoundBounds(ctx, si, tp); !allowed {
		return nil
	}
	if waits, err := (ciGate{store: e.Store, log: e.Log}).awaitsOtherChecks(ctx, si.ID, reading, e.CIWaits.timeout(g.target)); err != nil || waits {
		return err
	}
	if err := e.Store.RecordCIFixRound(ctx, si.ID, reading.headSHA, si.Round+1, ciFailures(reading.failing)); err != nil {
		return err
	}
	writerIdx, _ := tp.WriterRound()
	round, replaced, err := e.Store.ReplaceUnclaimedRound(ctx, si.ID, si.Round, e.storeRoles(si.Team, tp.Rounds[writerIdx]),
		"CI failed on the commit to review, so the writer repairs it first")
	if err != nil || !replaced {
		return err
	}
	e.Log.Info("fix round opening: forge CI failed before the review started", "shift", si.ID, "work_item", si.WorkItemID,
		"round", round, "head", reading.headSHA, "checks", checkList(reading.failing))
	return nil
}

// withdrawRepairOfPassedCI takes back the fix round for a failing forge CI when
// CI passes on the pull request's head before a worker claimed it, as after a
// person ran a flaky job again. An agent asked to repair a check that passes
// changes code that was right. The review that the repair replaced opens after
// all; a change that was already reviewed goes to a person.
func (e *Engine) withdrawRepairOfPassedCI(ctx context.Context, si store.ShiftInfo, tp plan.TeamPlan) error {
	failed, err := e.Store.CIFixBriefing(ctx, si.ID, si.Round)
	if err != nil || len(failed) == 0 {
		return err
	}
	unclaimed, err := e.Store.RoundUnclaimed(ctx, si.ID, si.Round)
	if err != nil || !unclaimed {
		return err
	}
	inherited, err := e.Store.InheritedDelivery(ctx, si.ID)
	if err != nil {
		return err
	}
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		return err
	}
	reports = append(inherited, reports...)
	g, found, err := e.gatedPullRequest(ctx, si, reports)
	if err != nil || !found {
		return err
	}
	reading, err := readForgeCI(ctx, g.forge, g.repo, g.pr)
	if err != nil || reading.verdict != ciGreen {
		e.Log.Debug("forge CI gate: the waiting repair goes on", "shift", si.ID, "head", reading.headSHA, "err", err)
		return nil
	}
	const why = "CI passes on this commit now, so there is nothing left to repair"
	if replacedReview(reports, si.Round) {
		round, replaced, err := e.Store.ReplaceUnclaimedRound(ctx, si.ID, si.Round, e.storeRoles(si.Team, tp.Rounds[len(tp.Rounds)-1]), why)
		if err == nil && replaced {
			e.Log.Info("review opening: forge CI passed before the repair started", "shift", si.ID, "work_item", si.WorkItemID, "round", round, "head", reading.headSHA)
		}
		return err
	}
	reviewed := si
	reviewed.Round--
	_, reason, more := e.nextFixRound(ctx, reviewed, tp, reports)
	if more {
		return nil
	}
	if withdrawn, err := e.Store.WithdrawUnclaimedRound(ctx, si.ID, si.Round, why); err != nil || !withdrawn {
		return err
	}
	e.Log.Info("fix round withdrawn: forge CI passed before the repair started", "shift", si.ID, "work_item", si.WorkItemID, "head", reading.headSHA)
	reports, reason, message, err := e.planEnding(ctx, si, reports, reason)
	if err != nil {
		return err
	}
	return e.close(ctx, si, reason, message, false, reports)
}

// reviewsTheWriting reports whether round is the one that reads what a writer
// delivered: the plan's last Round, or the review that ends a fix round.
func reviewsTheWriting(round int, tp plan.TeamPlan) bool {
	writerIdx, hasWriter := tp.WriterRound()
	last := len(tp.Rounds)
	return hasWriter && writerIdx < last-1 && round >= last && (round-last)%2 == 0
}

// closeForCILeftUnfixed closes a Shift whose writer was asked to fix the
// forge's CI and changed nothing, as it does when a test environment is down:
// it reported stuck, or that no change is needed while CI still fails. Another
// Round would read the same commit and the same failure. Only CI is missing, so
// the item follows its pull request like any other CI-parked one (ADR-0189).
// When the repair came before the review, the message says that nobody
// reviewed the change.
// A round that a review asked for is not one of these: its writer answers the
// reviewer, and CI only came along.
func (e *Engine) closeForCILeftUnfixed(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) (bool, error) {
	writer, found := unchangingWriter(reports, si.Round)
	if !found || requestsChanges(reports, si.Round-1) {
		return false, nil
	}
	failing, err := e.Store.CIFixBriefing(ctx, si.ID, si.Round)
	if err != nil || len(failing) == 0 {
		return false, err
	}
	why := writer.StuckReason
	if writer.Outcome == string(work.OutcomeNoChangeNeeded) {
		if still, err := e.ciStillFails(ctx, si, reports); err != nil || !still {
			return false, err
		}
		why = writer.Summary
	}
	return true, e.close(ctx, si, reasonCINotPassed, ciLeftUnfixedMessage(writer.Role, why, failing, replacedReview(reports, si.Round)), false, reports)
}

// unchangingWriter is the writing Run of round that delivered no change.
func unchangingWriter(reports []store.RunReport, round int) (store.RunReport, bool) {
	for _, r := range reports {
		if r.Round != round || !r.Writes || r.Shadow {
			continue
		}
		if r.Outcome == string(work.OutcomeStuck) || r.Outcome == string(work.OutcomeNoChangeNeeded) {
			return r, true
		}
	}
	return store.RunReport{}, false
}

// ciStillFails reports whether the forge says that the writer's checks fail on
// the pull request's head. CI it cannot read is left to the gate, which waits.
func (e *Engine) ciStillFails(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) (bool, error) {
	g, gated, err := e.gatedPullRequest(ctx, si, reports)
	if err != nil || !gated {
		return false, err
	}
	reading, err := readForgeCI(ctx, g.forge, g.repo, g.pr)
	return err == nil && reading.verdict == ciWritersToFix, nil
}

// replacedReview reports whether the fix round opened in place of a review that
// no worker had claimed.
func replacedReview(reports []store.RunReport, fixRound int) bool {
	return slices.ContainsFunc(reports, func(r store.RunReport) bool {
		return r.Round == fixRound-1 && !r.Writes && !r.Shadow && r.Outcome == ""
	})
}

func ciLeftUnfixedMessage(role, why string, failing []store.CIFailure, unreviewed bool) string {
	names := make([]string, 0, len(failing))
	for _, f := range failing {
		names = append(names, f.Context)
	}
	message := fmt.Sprintf("the forge's CI failed on the pull request's head (%s) and the %s, asked to fix it, changed nothing: “%s”. "+
		"When the change does not cause the failure, run CI on this head again: once it passes, the item is ready for review",
		strings.Join(quoted(names), ", "), role, clipped(strings.TrimRight(oneLine(why), "."), maxStuckReasonRunes))
	if unreviewed {
		message += ". No agent reviewed the change yet, because its review waited for this repair"
	}
	return message
}

func ciFixLoopMessage(reason string, failing []provider.CommitCheck) string {
	why := "the fix-round cap was reached"
	if reason == reasonLoopBudget {
		why = "the budget could not fund another fix round"
	}
	return fmt.Sprintf("the forge's CI still fails on the pull request's head and %s: %s. The pull request stays open and a person is asked to take over",
		why, checkList(failing))
}

func ciFailures(checks []provider.CommitCheck) []store.CIFailure {
	out := make([]store.CIFailure, 0, len(checks))
	for _, c := range checks {
		out = append(out, store.CIFailure{Context: c.Context, State: string(c.State), Description: c.Description, TargetURL: c.TargetURL})
	}
	return out
}

func checkList(checks []provider.CommitCheck) string {
	parts := make([]string, 0, len(checks))
	for _, c := range checks {
		parts = append(parts, describeCheck(c))
	}
	return strings.Join(parts, "; ")
}

func excusedList(excused []excusedCheck) string {
	parts := make([]string, 0, len(excused))
	for _, e := range excused {
		parts = append(parts, describeCheck(e.check)+", not sent to the writer because "+e.why)
	}
	return strings.Join(parts, "; ")
}

func checkNames(excused []excusedCheck) []string {
	names := make([]string, 0, len(excused))
	for _, e := range excused {
		names = append(names, e.check.Context)
	}
	return names
}

func describeCheck(c provider.CommitCheck) string {
	s := fmt.Sprintf("%q %s", c.Context, c.State)
	if d := strings.TrimSpace(c.Description); d != "" {
		s += fmt.Sprintf(" (%s)", d)
	}
	if c.TargetURL != "" {
		s += " " + c.TargetURL
	}
	return s
}
