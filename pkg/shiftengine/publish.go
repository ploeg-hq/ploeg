package shiftengine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ploeg-hq/ploeg/pkg/forgefacts"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// The blackboard's transport half (ADR-0011). A reading Run returns findings
// in its OutcomeReport; Ploeg puts them where a human is already looking —
// the pull request — and injects them into the next Round's prompt. The agent
// gains no client, tool or credential to take part (R6).
//
// Everything here is best-effort by design: a forge that is down, a Target
// that never resolved, or a Shift with no pull request yet must not stall the
// pipeline or lose an Outcome. Failures are logged, never returned into the
// lifecycle, and never block a state transition (blackboard spec).

// pullRequest finds the Shift's pull request in repository ("owner/name")
// from its Runs' stored facts: a Run's admitted delivery record, or for a Run
// from an older worker its last link to a pull request of repository. The
// last Run that names one wins.
func pullRequest(reports []store.RunReport, repository string) (link string, number int) {
	for _, r := range reports {
		if l, n := store.RunPullRequest(r.Delivery, r.Links, repository); n > 0 {
			link, number = l, n
		}
	}
	return link, number
}

// observedPullRequest reports whether a worker's own delivery record names the
// pull request, rather than a link its agent wrote.
func observedPullRequest(reports []store.RunReport) bool {
	return slices.ContainsFunc(reports, func(r store.RunReport) bool {
		return r.Delivery != nil && r.Delivery.Number > 0
	})
}

// linkOnForge returns link without its query and fragment when it points at a
// forge Ploeg is configured for, and "" otherwise.
func (e *Engine) linkOnForge(link string) string {
	named, err := url.Parse(strings.TrimSpace(link))
	if err != nil || named.Host == "" || named.User != nil {
		return ""
	}
	for _, configured := range e.ForgeURLs {
		forge, err := url.Parse(configured)
		if err == nil && strings.EqualFold(forge.Scheme, named.Scheme) && strings.EqualFold(forge.Host, named.Host) {
			return (&url.URL{Scheme: named.Scheme, Host: named.Host, Path: named.Path}).String()
		}
	}
	return ""
}

// publishRound posts one comment per reading Run of the round that just
// finished, attributed to its Role.
//
// Two evaluators can both observe the same completed Round before one wins the
// round-advance CAS. They take turns under the pull request's findings lease,
// and the later one finds each Run's marker and posts nothing. When the lease
// or the list fails the findings are posted anyway: a duplicated comment is
// visible and harmless; a missing one loses the review a human is waiting for.
func (e *Engine) publishRound(ctx context.Context, si store.ShiftInfo, reports []store.RunReport, round int) {
	if len(e.Forges) == 0 {
		return
	}
	answered := e.answerComments(ctx, si, reports, round)
	var pending []store.RunReport
	unanswered := map[int64][]string{}
	for _, r := range reports {
		if takenOver(r) {
			continue
		}
		if r.Round == round && (changedNothing(r) || gaveUp(r)) {
			unanswered[r.RunID] = e.askedForChanges(ctx, si, reports, r, answered)
		}
		if r.Round == round && !r.Shadow && (len(unanswered[r.RunID]) > 0 || worthAComment(r)) {
			pending = append(pending, r)
		}
	}
	if len(pending) == 0 {
		return
	}

	t, skip := e.thread(ctx, si, reports)
	if skip != "" {
		e.Log.Info("findings not published: "+skip,
			"shift", si.ID, "work_item", si.WorkItemID, "round", round, "findings", len(pending))
		return
	}
	fp, repo, pr := t.forge, t.repo, t.pr
	release, err := e.awaitCommentLease(ctx, t, findingsSlotKey)
	if err != nil {
		e.Log.Warn("findings published without their lease: "+err.Error(), "shift", si.ID, "repo", repo, "pr", pr)
	} else {
		defer release()
	}
	published, err := fp.Comments(ctx, repo, pr)
	if err != nil {
		e.Log.Warn("findings published without a look for earlier ones: comments list failed",
			"shift", si.ID, "repo", repo, "pr", pr, "err", err)
	}

	for _, r := range pending {
		if hasComment(published, findingsMarker(r.RunID)) {
			e.Log.Info("findings already published", "shift", si.ID, "role", r.Role,
				"round", r.Round, "repo", repo, "pr", pr)
			continue
		}
		comment := findingsComment(r)
		if askedBy := unanswered[r.RunID]; len(askedBy) > 0 {
			comment = unansweredComment(r, askedBy, hearsComments(fp))
		}
		if err := fp.Comment(ctx, repo, pr, comment); err != nil {
			e.Log.Error("findings comment failed", "shift", si.ID, "role", r.Role,
				"repo", repo, "pr", pr, "err", err)
			continue
		}
		e.Log.Info("findings published", "shift", si.ID, "role", r.Role,
			"round", r.Round, "repo", repo, "pr", pr)
	}
}

// worthAComment reports whether a Run has something to say to the people on
// the pull request. The forge mails each comment to them.
func worthAComment(r store.RunReport) bool {
	cutShort := strings.TrimSpace(r.Findings) != "" && (r.StuckReason != "" || r.FailureReason != "")
	return harness.WithoutBaseCurrent(r.Findings) != "" || cutShort || len(r.FindingItems) > 0 || len(r.FindingAnswers) > 0 || updateAccount(r) != ""
}

func hasComment(comments []provider.Comment, marker string) bool {
	return slices.ContainsFunc(comments, func(c provider.Comment) bool {
		return strings.HasPrefix(strings.TrimSpace(c.Body), marker)
	})
}

// prThread is where the Shift's pull request conversation lives.
type prThread struct {
	forge   provider.ForgeProvider
	forgeID string
	repo    string
	pr      int
	// waitsForPerson is a Work Item no request for changes starts an agent on.
	waitsForPerson bool
}

// pullRequestThread resolves the forge, repository and number of the Shift's
// pull request. A non-empty skip says why there is nowhere to comment.
func (e *Engine) pullRequestThread(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) (fp provider.ForgeProvider, repo string, pr int, skip string) {
	t, skip := e.thread(ctx, si, reports)
	return t.forge, t.repo, t.pr, skip
}

func (e *Engine) thread(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) (prThread, string) {
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err != nil {
		return prThread{}, "work item read failed"
	}
	if item.Target == nil {
		return prThread{}, "work item has no resolved target"
	}
	if item.Silent {
		return prThread{}, "the reading is silent"
	}
	repo := item.Target.Owner + "/" + item.Target.Repo
	_, pr := pullRequest(reports, repo)
	if pr == 0 && (item.Origin == work.OriginPullRequest || si.OwnWork) {
		// The Shift reads a pull request a person or a bot opened (ADR-0109,
		// ADR-0227): the thread is that pull request, recorded by Ploeg, not
		// by a Run.
		pr = item.SourcePR
	}
	if pr == 0 {
		return prThread{}, "no pull request on this shift yet"
	}
	fp, skip := e.forgeOf(*item.Target)
	return prThread{forge: fp, forgeID: e.forgeID(*item.Target), repo: repo, pr: pr,
		waitsForPerson: item.State == work.StateNeedsHuman || item.State == work.StateStale}, skip
}

// taskOf links the tracker's task a Shift works for. A repair or a rebase
// works for the task its pull request was opened for.
func (e *Engine) taskOf(ctx context.Context, si store.ShiftInfo) string {
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err == nil && item.RepairsPullRequest() {
		var source int64
		if source, err = strconv.ParseInt(item.SourceWorkItemID, 10, 64); err == nil {
			item, err = e.Store.WorkItem(ctx, source)
		}
	}
	if err != nil {
		e.Log.Warn("the usage report names no task: work item read failed", "shift", si.ID, "err", err)
		return ""
	}
	if item.Origin == work.OriginPullRequest || untrusted.WebLink(item.URL) == "" {
		return ""
	}
	return untrusted.MarkdownLink(work.Reference(item)+" "+item.Title, item.URL)
}

func (e *Engine) followLink(ctx context.Context, si store.ShiftInfo) string {
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err != nil {
		e.Log.Warn("the usage report does not link the work item: work item read failed", "shift", si.ID, "err", err)
		return ""
	}
	return e.PrivateWorkItemLink(ctx, item)
}

func (e *Engine) targetForge(ctx context.Context, si store.ShiftInfo) (fp provider.ForgeProvider, repo, skip string) {
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err != nil {
		return nil, "", "work item read failed"
	}
	if item.Target == nil {
		return nil, "", "work item has no resolved target"
	}
	fp, skip = e.forgeOf(*item.Target)
	return fp, item.Target.Owner + "/" + item.Target.Repo, skip
}

func (e *Engine) forgeID(target work.Target) string {
	if target.Forge == "" {
		return e.DefaultForge
	}
	return target.Forge
}

func (e *Engine) forgeOf(target work.Target) (provider.ForgeProvider, string) {
	forgeID := e.forgeID(target)
	fp, ok := e.Forges[forgeID]
	if !ok {
		return nil, "no provider for forge " + strconv.Quote(forgeID)
	}
	return fp, ""
}

// stoppedBeforeReady reports whether a close reason says that the Shift ran
// out of money, tries or passing checks, so that its pull request is not one
// to merge as it stands.
func stoppedBeforeReady(closeReason string) bool {
	switch closeReason {
	case reasonFixCap, reasonLoopBudget, reasonChecksNotPassed, reasonCINotPassed:
		return true
	}
	return strings.HasPrefix(closeReason, reasonPoolExhausted) || strings.HasPrefix(closeReason, reasonPoolHeld)
}

// budgetExhausted reports whether a close reason says the Shift's pool could
// not fund another Round.
func budgetExhausted(closeReason string) bool {
	return closeReason == reasonLoopBudget || strings.HasPrefix(closeReason, reasonPoolExhausted)
}

// usd formats a dollar amount with two decimals.
func usd(v float64) string {
	return "$" + strconv.FormatFloat(math.Round(v*100)/100+0, 'f', 2, 64)
}

// budgetSummary states the pool's spent, reserved and total amounts.
func budgetSummary(l store.ShiftLedger) string {
	return fmt.Sprintf("the budget pool could not fund another Round. Spent %s, reserved %s, pool %s.",
		usd(l.Spent), usd(l.Reserved), usd(l.Budget))
}

// budgetComment is the pull request comment for a Shift that ran out of budget.
func budgetComment(l store.ShiftLedger) string {
	return "### Budget exhausted\n\nPloeg stopped working on this pull request: " + budgetSummary(l) +
		"\n\nA person is asked to take over.\n\n<sub>Posted by Ploeg.</sub>"
}

// questionsComment is the pull request comment for a Shift that waits for a
// person's answer. The people who can answer work on the pull request, and an
// answer in a review there reaches the next Run.
func questionsComment(questions []harness.BriefedQuestion) string {
	var b strings.Builder
	b.WriteString("### Ploeg needs an answer\n\nNo agent goes on with this pull request until a person has answered.\n\n")
	writeQuestionList(&b, questions)
	b.WriteString("Answer in a review here that requests changes, then assign the task to Ploeg again. Or answer in the application you follow this work in.\n\n<sub>Posted by Ploeg.</sub>")
	return b.String()
}

// publishNotice posts body on the Shift's pull request, if one exists.
// Failures are logged, never returned.
func (e *Engine) publishNotice(ctx context.Context, si store.ShiftInfo, notice, body string) {
	if len(e.Forges) == 0 {
		return
	}
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		e.Log.Error(notice+" not published: reports read failed", "shift", si.ID, "err", err)
		return
	}
	fp, repo, pr, skip := e.pullRequestThread(ctx, si, reports)
	if skip != "" {
		e.Log.Info(notice+" not published: "+skip, "shift", si.ID, "work_item", si.WorkItemID)
		return
	}
	if err := fp.Comment(ctx, repo, pr, body); err != nil {
		e.Log.Error(notice+" comment failed", "shift", si.ID, "repo", repo, "pr", pr, "err", err)
		return
	}
	e.Log.Info(notice+" published", "shift", si.ID, "repo", repo, "pr", pr)
}

const (
	usageReportSlotKey   = "usage-report"
	findingsSlotKey      = "findings"
	usageReportWriteTime = 30 * time.Second
	commentLease         = 2 * usageReportWriteTime
	commentLeaseWait     = 10 * time.Second
	commentLeasePoll     = 200 * time.Millisecond
)

// publishUsageReport maintains the one usage report comment on the Shift's
// pull request: it renders the Shift's usage and evidence, finds the comment
// by its marker and edits it, or creates it when there is none.
//
// Best-effort and outside the lifecycle (R2, R3): every failure is logged and
// skipped, and none changes an Outcome, a close reason or a Work Item state.
// A failed list is a skip, never a blind post, because a comment we cannot see
// is a duplicate waiting to happen on the next refresh (design D6). Writers
// take turns under the pull request's usage report lease, so two evaluators
// cannot both find no report and both post one; the report is rendered once
// the lease is held, so the later writer shows the later numbers.
func (e *Engine) publishUsageReport(ctx context.Context, si store.ShiftInfo) {
	if !e.UsageReport || len(e.Forges) == 0 {
		return
	}
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		e.Log.Error("usage report not published: reports read failed", "shift", si.ID, "err", err)
		return
	}
	t, skip := e.thread(ctx, si, reports)
	if skip != "" {
		e.Log.Info("usage report not published: "+skip, "shift", si.ID, "work_item", si.WorkItemID)
		return
	}
	release, err := e.awaitCommentLease(ctx, t, usageReportSlotKey)
	if err != nil {
		e.Log.Warn("usage report not published: "+err.Error(), "shift", si.ID, "repo", t.repo, "pr", t.pr)
		return
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, usageReportWriteTime)
	defer cancel()
	e.writeUsageReport(ctx, si, t)
}

func (e *Engine) awaitCommentLease(ctx context.Context, t prThread, key string) (release func(), err error) {
	slot := store.CommentSlot{Forge: t.forgeID, Repo: t.repo, Number: t.pr, Key: key}
	deadline := time.Now().Add(commentLeaseWait)
	for {
		release, held, err := e.Store.ClaimPullRequestComment(ctx, slot, commentLease)
		if err != nil {
			return nil, fmt.Errorf("lease claim failed: %w", err)
		}
		if held {
			return release, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("another writer still holds the comment")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(commentLeasePoll):
		}
	}
}

func (e *Engine) writeUsageReport(ctx context.Context, si store.ShiftInfo, t prThread) {
	fp, repo, pr := t.forge, t.repo, t.pr
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		e.Log.Error("usage report not published: reports read failed", "shift", si.ID, "err", err)
		return
	}
	usage, err := e.Store.ShiftUsage(ctx, si.ID)
	if err != nil {
		e.Log.Error("usage report not published: usage read failed", "shift", si.ID, "err", err)
		return
	}
	body := usageReport(usageReportInput{
		Shift:             usage,
		Ledger:            usage.Ledger,
		TraceID:           traceAlias(usage.Runs),
		Evidence:          parseEvidence(reports),
		Checks:            e.forgeChecks(ctx, si, t),
		Links:             e.ReportLinks,
		Task:              e.taskOf(ctx, si),
		Follow:            e.followLink(ctx, si),
		SentBackByReview:  e.startsOnReview(si, t),
		SentBackByComment: hearsComments(t.forge),
	})

	comments, err := fp.Comments(ctx, repo, pr)
	if err != nil {
		// Do not post blind: without the thread we cannot know whether the
		// report already exists, and a second copy is exactly what the marker
		// is for.
		e.Log.Error("usage report not published: comments list failed", "shift", si.ID, "repo", repo, "pr", pr, "err", err)
		return
	}
	for _, c := range comments {
		if strings.HasPrefix(strings.TrimSpace(c.Body), usageReportMarker) {
			if err := fp.EditComment(ctx, repo, pr, c.ID, body); err != nil {
				e.Log.Error("usage report edit failed", "shift", si.ID, "repo", repo, "pr", pr, "comment", c.ID, "err", err)
				return
			}
			e.Log.Info("usage report updated", "shift", si.ID, "repo", repo, "pr", pr, "comment", c.ID)
			return
		}
	}
	if err := fp.Comment(ctx, repo, pr, body); err != nil {
		e.Log.Error("usage report comment failed", "shift", si.ID, "repo", repo, "pr", pr, "err", err)
		return
	}
	e.Log.Info("usage report published", "shift", si.ID, "repo", repo, "pr", pr)
}

// startsOnReview reports whether a review with comments of the thread's pull
// request, or a request for changes, starts an agent.
func (e *Engine) startsOnReview(si store.ShiftInfo, t prThread) bool {
	return e.SentBackByReview != nil && e.SentBackByReview(si.Team) && !t.waitsForPerson &&
		!si.ReadsOnly() && si.Kind != work.KindPrepareRepository
}

// startsOnComment reports whether a comment that calls the agent starts one.
func (e *Engine) startsOnComment(si store.ShiftInfo, t prThread) bool {
	return hearsComments(t.forge) && e.startsOnReview(si, t)
}

// hearsComments reports whether the forge tells Ploeg about every comment on a
// pull request, and not only about reviews.
func hearsComments(fp provider.ForgeProvider) bool {
	_, hears := fp.(provider.CommentAcknowledger)
	return hears
}

func (e *Engine) forgeChecks(ctx context.Context, si store.ShiftInfo, t prThread) ForgeChecks {
	checks := e.whatThePullRequestChanges(ctx, si, t)
	facts, err := t.forge.PullRequestFacts(ctx, t.repo, t.pr)
	if err != nil {
		e.Log.Warn("usage report without the forge's checks: pull request facts", "shift", si.ID, "repo", t.repo, "pr", t.pr, "err", err)
		return checks
	}
	ci, err := forgefacts.CI(ctx, t.forge, t.repo, facts.HeadSHA)
	if err != nil {
		e.Log.Warn("usage report without the forge's checks: commit status", "shift", si.ID, "repo", t.repo, "pr", t.pr, "err", err)
		return checks
	}
	if ci == nil {
		return checks
	}
	checks.State, checks.Commit = ci.State, facts.HeadSHA
	for _, c := range ci.Checks {
		if c.Failed() {
			checks.Failing = append(checks.Failing, c.Context)
		}
	}
	return checks
}

// whatThePullRequestChanges reads the paths and the diff of a pull request for
// the changes a reviewer should see before its checks.
func (e *Engine) whatThePullRequestChanges(ctx context.Context, si store.ShiftInfo, t prThread) ForgeChecks {
	reader, ok := t.forge.(provider.ChangedPathsReader)
	if !ok {
		return ForgeChecks{}
	}
	changed, err := reader.ChangedPaths(ctx, t.repo, t.pr)
	if err != nil {
		e.Log.Warn("usage report without what the pull request changes: changed paths", "shift", si.ID, "repo", t.repo, "pr", t.pr, "err", err)
		return ForgeChecks{}
	}
	diff := e.pullRequestDiff(ctx, si, t)
	return ForgeChecks{Weakened: changesToChecks(changed.Paths, diff), Unwanted: addsUnwantedFiles(changed, diff)}
}

func (e *Engine) pullRequestDiff(ctx context.Context, si store.ShiftInfo, t prThread) []byte {
	reader, ok := t.forge.(provider.PullRequestDiffReader)
	if !ok {
		return nil
	}
	diff, _, err := reader.PullRequestDiff(ctx, t.repo, t.pr, provider.MaxDiffBytes)
	if err != nil {
		e.Log.Warn("usage report without what the lines of a pull request change: diff", "shift", si.ID, "repo", t.repo, "pr", t.pr, "err", err)
		return nil
	}
	return diff
}

// RefreshUsageReport re-renders and updates the usage report after a late
// settlement has moved its numbers. It is a no-op for a Shift with no pull
// request and returns no error for one, so the sweep treats it as best-effort
// (R2, R3).
func (e *Engine) RefreshUsageReport(ctx context.Context, shiftID int64) error {
	if !e.UsageReport {
		return nil
	}
	si, err := e.Store.ShiftInfoByID(ctx, shiftID)
	if err != nil {
		return err
	}
	e.publishUsageReport(ctx, si)
	return nil
}

// findingsMarker identifies the comment of one Run's findings. The comment
// starts with it, so findings that quote another Run's marker match nothing.
func findingsMarker(runID int64) string {
	return fmt.Sprintf("<!-- ploeg:findings run=%d -->", runID)
}

// findingsComment renders one Role's findings for the pull request thread.
// Attribution first: a human scanning the thread needs to know which
// specialist said what before they read the prose. A person decides on the
// verdict, one line and the names of the open findings; the prose behind them
// is folded. What the agent wrote is quoted and cannot mention, link behind
// words or embed (F-37). Which pull request goes first stands above the fold: a
// person merges by it (ADR-0226).
func findingsComment(r store.RunReport) string {
	var b strings.Builder
	b.WriteString(findingsMarker(r.RunID) + "\n\n")
	fmt.Fprintf(&b, "### %s — round %d%s\n\n", r.Name(), r.Round, saidOfTheChange(r))
	var folded strings.Builder
	if r.Summary != "" && !accountSaysItAll(r) {
		to := &b
		if utf8.RuneCountInString(r.Summary) > maxShownSummary {
			to = &folded
		}
		fmt.Fprintf(to, "_%s_\n\n", untrusted.MarkdownLine(r.Summary))
	}
	writeFindingNames(&b, r.FindingItems)

	findings, fit := harness.CutFit(harness.WithoutBaseCurrent(r.Findings))
	if fit != "" {
		b.WriteString(untrusted.MarkdownQuote(fit) + "\n\n")
	}
	if account := updateAccount(r); account != "" {
		folded.WriteString("What the agent says it changed:\n\n" + untrusted.MarkdownQuote(account) + "\n\n")
	}
	if findings != "" {
		folded.WriteString(untrusted.MarkdownQuote(findings))
	}
	writeFindingItems(&folded, r.FindingItems)
	writeFindingAnswers(&folded, r.FindingAnswers)
	if text := strings.TrimSpace(folded.String()); text != "" {
		what := "The whole review"
		if r.Writes {
			what = "What the agent did"
		}
		b.WriteString("<details>\n<summary>" + what + "</summary>\n\n" + text + "\n\n</details>\n\n")
	}
	if r.Writes {
		b.WriteString("<sub>Posted by Ploeg for the writing Run that pushed this branch.</sub>")
	} else {
		b.WriteString("<sub>Posted by Ploeg on behalf of the reviewing agent" + whatItRead(r) + ". It could not push to this branch.</sub>")
	}
	return b.String()
}

// maxShownSummary is how long an agent's summary may be to stand above the fold.
// An agent that writes no summary of its own leaves its last words there.
const maxShownSummary = 180

// writeFindingNames lists what a reviewer found, one line each. The folded
// review holds the explanation and the place.
func writeFindingNames(b *strings.Builder, items []harness.ReviewFinding) {
	for _, f := range items {
		b.WriteString("- ")
		if f.Severity != "" {
			fmt.Fprintf(b, "%s: ", strings.ReplaceAll(f.Severity, "_", " "))
		}
		b.WriteString(untrusted.MarkdownLine(f.Title) + "\n")
	}
	if len(items) > 0 {
		b.WriteString("\n")
	}
}

// saidOfTheChange ends a comment's heading with a reviewer's Verdict, so a
// person reads it before the findings.
func saidOfTheChange(r store.RunReport) string {
	switch {
	case r.Writes:
		return ""
	case r.Verdict == harness.VerdictApprove:
		return ": approved"
	case r.Verdict == harness.VerdictRequestChanges:
		return ": asks for changes"
	}
	return ""
}

// accountSaysItAll reports whether a writer finished and said what it changed.
// Its summary is then the worker's own line that the pull request was updated.
func accountSaysItAll(r store.RunReport) bool {
	return r.Writes && r.FailureReason == "" && r.StuckReason == "" && updateAccount(r) != ""
}

func changedNothing(r store.RunReport) bool {
	return r.Writes && !r.Shadow && r.Outcome == string(work.OutcomeNoChangeNeeded)
}

func gaveUp(r store.RunReport) bool {
	return r.Writes && !r.Shadow && r.Outcome == string(work.OutcomeStuck)
}

// askedForChanges names the people whose request for changes the writing Run r
// was the first of its Shift to work on. A person who got an answer under each
// of their comments is left out, unless r gave up: that stops the work, which
// none of those answers says.
func (e *Engine) askedForChanges(ctx context.Context, si store.ShiftInfo, reports []store.RunReport, r store.RunReport, answered answeredComments) []string {
	notes, err := e.Store.ShiftReviews(ctx, si.ID, r.Round)
	if err != nil {
		e.Log.Error("people who asked for changes are not told that none were made: reviews read failed", "shift", si.ID, "round", r.Round, "err", err)
		return nil
	}
	wroteBefore := 0
	for _, earlier := range reports {
		if earlier.Writes && !earlier.Shadow && earlier.Round < r.Round {
			wroteBefore = max(wroteBefore, earlier.Round)
		}
	}
	var people []string
	for _, n := range notes {
		if n.Comment || n.Round <= wroteBefore || slices.Contains(people, n.Reviewer) {
			continue
		}
		if gaveUp(r) || !answered.allAnswered(notes, n.Reviewer) {
			people = append(people, n.Reviewer)
		}
	}
	return people
}

// unansweredComment tells the people whose request for changes a writing Run
// did not follow that it stays undone, and why. The forge shows them no push,
// and Ploeg counts their request as handled, so nothing else does.
func unansweredComment(r store.RunReport, askedBy []string, heard bool) string {
	names := make([]string, len(askedBy))
	for i, person := range askedBy {
		names[i] = "`" + untrusted.PlainText(person) + "`"
	}
	asked := strings.Join(names, " and ")
	happened := "The agent changed nothing for what " + asked + " asked for."
	said := cmp.Or(strings.TrimSpace(r.Solution), strings.TrimSpace(r.Summary))
	next := "Submit another review if this does not settle it."
	if heard {
		next = "Submit another review, or start a comment with `/ploeg`, if this does not settle it."
	}
	if gaveUp(r) {
		happened = "The agent could not finish what " + asked + " asked for and needs a person."
		said = cmp.Or(strings.TrimSpace(r.StuckReason), strings.TrimSpace(r.Summary))
		next = "No agent goes on by itself. Solve this first, then assign the task to Ploeg again or restart it in the application you follow this work in."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n### %s — round %d\n\n%s", findingsMarker(r.RunID), r.Name(), r.Round, happened)
	if said != "" {
		b.WriteString(" It says:\n\n" + untrusted.MarkdownQuote(clipped(said, maxAnswerRunes)))
	}
	if findings := harness.WithoutBaseCurrent(r.Findings); findings != "" {
		b.WriteString("\n\n" + untrusted.MarkdownQuote(findings))
	}
	writeFindingItems(&b, r.FindingItems)
	writeFindingAnswers(&b, r.FindingAnswers)
	b.WriteString("\n\n" + next + "\n\n<sub>Posted by Ploeg for the writing Run.</sub>")
	return b.String()
}

// whatItRead names the commit a review is about: the thread also shows the
// commits people pushed while the agent read.
func whatItRead(r store.RunReport) string {
	commit := readCommit(r)
	if commit == "" {
		return ""
	}
	return ", which read commit " + short(commit)
}

// updateAccount is what a writing Run says it changed on a pull request that
// was already open. The pull request's own description tells it for the Run
// that opened the pull request, and nothing else does for a later one.
func updateAccount(r store.RunReport) string {
	if !r.Writes || r.Outcome != string(work.OutcomePRUpdated) {
		return ""
	}
	return strings.TrimSpace(r.Solution)
}

// notifyTracker closes the loop the factory opens: a Shift that has stopped
// tells the board what happened, with the pull request to look at. Without
// this the handoff is something a person notices, not something they are told
// (blackboard spec, "a person is asked to merge").
//
// Called for every TERMINAL settle — see Engine.close. It was called only for
// needs_human, which meant the successful path said nothing.
// deliveredPullRequest is the link to the pull request these Runs delivered.
// unknownForge reports that an agent named one on a forge Ploeg does not know,
// which is never shown to a person.
func (e *Engine) deliveredPullRequest(item work.WorkItem, reports []store.RunReport) (link string, unknownForge bool) {
	var repository string
	if item.Target != nil {
		repository = item.Target.Owner + "/" + item.Target.Repo
	}
	link, _ = pullRequest(reports, repository)
	if link == "" || item.Target != nil || observedPullRequest(reports) {
		return link, false
	}
	link = e.linkOnForge(link)
	return link, link == ""
}

// takenBack reports whether the pull request of an earlier Shift changes
// nothing any more, as after a person asked for all of it to go. A pull
// request this Shift opened is not asked: a forge lists its files some time
// after it opens, so an empty list proves nothing then.
func (e *Engine) takenBack(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) bool {
	_, repo, pr, skip := e.pullRequestThread(ctx, si, reports)
	if skip != "" {
		return false
	}
	earlier, err := e.Store.LastDelivery(ctx, si.WorkItemID, si.ID)
	if err != nil {
		e.Log.Error("tracker write-back: earlier delivery read failed", "shift", si.ID, "err", err)
		return false
	}
	if _, before := pullRequest(earlier, repo); before != pr {
		return false
	}
	return e.changesNothing(ctx, si, reports)
}

// changesNothing reports whether the forge lists no changed file on the
// Shift's pull request. A forge that does not say, or says nothing, is no.
func (e *Engine) changesNothing(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) bool {
	fp, repo, pr, skip := e.pullRequestThread(ctx, si, reports)
	reader, can := fp.(provider.ChangedPathsReader)
	if skip != "" || !can {
		return false
	}
	changed, err := reader.ChangedPaths(ctx, repo, pr)
	if err != nil {
		e.Log.Warn("tracker write-back: changed files read failed", "shift", si.ID, "pr", pr, "err", err)
		return false
	}
	return len(changed.Paths) == 0
}

func (e *Engine) notifyTracker(ctx context.Context, si store.ShiftInfo, settled work.State, closeReason, reason string, budget *store.ShiftLedger, questions []harness.BriefedQuestion) {
	if len(e.Trackers) == 0 {
		return
	}
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err != nil {
		e.Log.Error("tracker write-back skipped: work item read failed", "shift", si.ID, "err", err)
		return
	}
	if item.RepairsPullRequest() && settled == work.StateNeedsHuman {
		e.notifySourceOfFollowUp(ctx, si, item, reason)
		return
	}
	if item.RepairsPullRequest() && settled == work.StateAwaitingReview {
		e.notifySourceOfEmptyPullRequest(ctx, si, item)
		return
	}
	task, err := toldAbout(ctx, e.Store, item)
	if err != nil {
		e.Log.Error("tracker write-back skipped: first version read failed", "shift", si.ID, "err", err)
		return
	}
	if task.Provider == work.ProviderPloeg {
		e.Log.Info("tracker write-back skipped: the work item exists only in Ploeg", "shift", si.ID)
		return
	}
	tp, ok := e.Trackers[task.Provider]
	if !ok {
		e.Log.Warn("tracker write-back skipped: no provider", "provider", task.Provider, "shift", si.ID)
		return
	}
	version := item.VersionOf != ""

	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		e.Log.Error("tracker write-back: reports read failed", "shift", si.ID, "err", err)
	}
	delivered := reports
	if closeReason == reasonRequestWithdrawn {
		if delivered, err = e.Store.LastDelivery(ctx, si.WorkItemID, si.ID); err != nil {
			e.Log.Error("tracker write-back: earlier delivery read failed", "shift", si.ID, "err", err)
		}
	}
	link, unknownForge := e.deliveredPullRequest(item, delivered)
	if unknownForge {
		reason += "; the agent named a pull request on a forge Ploeg is not configured for, which is not shown here"
	}

	notice := trackerNotice{settled: settled, reason: reason, closeReason: closeReason, link: link, runs: len(reports), rounds: si.Round, budget: budget,
		reviewMissing: closeReason == reasonReviewFailed, stuck: stuckRun(reports), doneOnMerge: e.TrackerDoneOnMerge,
		notReady: stoppedBeforeReady(closeReason), answer: answeringRun(closeReason, reports), account: everydayAccount(reports)}
	if closeReason == reasonCINotPassed {
		notice.stuck = nil
	}
	if several, err := e.Store.HasVersions(ctx, si.WorkItemID); err != nil {
		e.Log.Error("tracker write-back: versions read failed", "shift", si.ID, "err", err)
	} else if several {
		notice.versionBy, notice.compareAt = versionBy(item), workItemLink(e.ReportLinks, si.WorkItemID)
	}
	notice.takenBack = settled == work.StateAwaitingReview && link != "" && e.takenBack(ctx, si, reports)
	if settled == work.StateAwaitingReview {
		e.describeHandover(ctx, si, delivered, &notice)
	}
	if lastReviewRequestsChanges(reports) {
		notice.notReady, notice.rejection = true, lastReview(reports)
	}
	if closeReason == reasonQuestionForPerson {
		notice.questions = questions
		_, reads := tp.(provider.ReplyReader)
		notice.answerHere = reads && !version
	}
	if _, byPerson := settledByPerson(closeReason); byPerson {
		if version && settled != work.StateDone {
			e.settleTaskStatus(ctx, si, tp, task.ExternalID)
			return
		}
		if settled == work.StateDone && e.Versions != nil {
			e.Versions.SettleVersions(ctx)
		}
		tellTrackerSettled(ctx, e.Log.With("shift", si.ID), tp, task.ExternalID,
			settledNotice{next: settled, link: link, markDone: e.TrackerDoneOnMerge, rejection: notice.rejection})
		return
	}

	// Write-back failure is logged, never propagated: the Work Item state and
	// the audit rows are already correct, and losing them to a tracker outage
	// would be the worse trade (blackboard spec).
	if err := tp.Comment(ctx, task.ExternalID, trackerMessage(notice)); err != nil {
		e.Log.Error("tracker comment failed", "shift", si.ID, "external_id", task.ExternalID, "err", err)
	}
	// Ploeg NEVER reports an item done, whatever its own state says.
	//
	// This deployment's Definition of Done is "in production, monitored,
	// first telemetry observed". Ploeg opens a pull request and stops — it
	// does not merge, deploy, or watch a graph, so it is never in a position
	// to know the item is finished. Closing the task here would hide work
	// that still owes a merge, a release and a look at the dashboards, and
	// the comment we just posted literally asks a person to merge it.
	//
	// So the tracker is told awaiting_review or needs_human. The provider drops anything
	// that is not `done`, which makes this a deliberate no-op today rather
	// than an accidental one — keep the call, because a provider whose
	// tracker HAS an in-review column should be free to use it.
	//
	// A merge is the exception an operator may ask for (TrackerDoneOnMerge),
	// and tellTrackerSettled above makes it.
	if settled != work.StateAwaitingReview {
		e.settleTaskStatus(ctx, si, tp, task.ExternalID)
		return
	}
	if err := tp.SetStatus(ctx, task.ExternalID, work.StateAwaitingReview); err != nil {
		e.Log.Error("tracker status write failed", "shift", si.ID, "external_id", task.ExternalID, "err", err)
	}
}

// settleTaskStatus moves the task of a Shift that stopped before a pull
// request was ready to what the task now waits for.
func (e *Engine) settleTaskStatus(ctx context.Context, si store.ShiftInfo, tp provider.TrackerProvider, externalID string) {
	status, err := statusAfterStop(ctx, e.Store, si.WorkItemID)
	if err != nil {
		e.Log.Error("tracker status not written: versions read failed", "shift", si.ID, "err", err)
		return
	}
	if status == work.StateActive {
		return
	}
	if err := tp.SetStatus(ctx, externalID, status); err != nil {
		e.Log.Error("tracker status write failed", "shift", si.ID, "external_id", externalID, "err", err)
	}
}

// notifySourceOfFollowUp tells the task a Follow-Up came from that the
// Follow-Up stopped for a person. The Follow-Up has no task of its own, and
// the source's last message still asks for a review and a merge.
func (e *Engine) notifySourceOfFollowUp(ctx context.Context, si store.ShiftInfo, followUp work.WorkItem, reason string) {
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		e.Log.Error("follow-up write-back: reports read failed", "shift", si.ID, "err", err)
	}
	if stuck := stuckRun(reports); stuck != nil && strings.TrimSpace(stuck.StuckReason) != "" {
		reason = clipped(oneLine(stuck.StuckReason), maxStuckReasonRunes)
	}
	e.commentOnSource(ctx, si, followUp, followUpStoppedMessage(followUp, reason))
}

// notifySourceOfEmptyPullRequest tells the task a Follow-Up came from that its
// pull request changes nothing any more, as after a rebase onto a base branch
// where someone made the same change. The source's last message still asks for
// a review and a merge.
func (e *Engine) notifySourceOfEmptyPullRequest(ctx context.Context, si store.ShiftInfo, followUp work.WorkItem) {
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		e.Log.Error("follow-up write-back: reports read failed", "shift", si.ID, "err", err)
		return
	}
	if e.changesNothing(ctx, si, reports) {
		e.commentOnSource(ctx, si, followUp, emptyPullRequestMessage(followUp))
	}
}

func (e *Engine) commentOnSource(ctx context.Context, si store.ShiftInfo, followUp work.WorkItem, message string) {
	sourceID, err := strconv.ParseInt(followUp.SourceWorkItemID, 10, 64)
	if err != nil {
		return
	}
	source, err := e.Store.WorkItem(ctx, sourceID)
	if err == nil {
		source, err = toldAbout(ctx, e.Store, source)
	}
	if err != nil {
		e.Log.Error("follow-up write-back skipped: source work item read failed", "shift", si.ID, "source", sourceID, "err", err)
		return
	}
	tp, ok := e.Trackers[source.Provider]
	if !ok {
		return
	}
	if err := tp.Comment(ctx, source.ExternalID, message); err != nil {
		e.Log.Error("follow-up write-back: tracker comment failed", "shift", si.ID, "external_id", source.ExternalID, "err", err)
	}
}

func emptyPullRequestMessage(followUp work.WorkItem) string {
	base := "the branch it targets"
	if followUp.Target != nil && followUp.Target.BaseBranch != "" {
		base = "`" + untrusted.PlainText(followUp.Target.BaseBranch) + "`"
	}
	return fmt.Sprintf("Pull request %d of this item changes nothing any more: nothing in it differs from %s. Nothing is left to merge.\n\n"+
		"Close the pull request, and this task if you need nothing else. Otherwise say in a comment what you want, take Ploeg's account off the task and assign it again.\n",
		followUp.SourcePR, base)
}

func followUpStoppedMessage(followUp work.WorkItem, reason string) string {
	return fmt.Sprintf("An agent worked on pull request %d of this item and stopped before it was done, so the pull request is not ready to merge.\n\n"+
		"**It worked on:** %s\n**Why it stopped:** %s\n\n"+
		"Finish it on the pull request's own branch, or take Ploeg's account off the task and assign it again to start a new attempt.\n",
		followUp.SourcePR, untrusted.PlainText(followUp.Title), untrusted.PlainText(reason))
}

// trackerNotice is what a closed Shift tells its tracker item. A non-nil
// budget adds the budget-exhaustion notice with the pool's amounts.
type trackerNotice struct {
	settled work.State
	// reason is why the Shift closed in Ploeg's own words, closeReason its code.
	reason, closeReason, link string
	runs, rounds              int
	budget                    *store.ShiftLedger
	reviewMissing             bool
	stuck                     *store.RunReport
	// notReady is a pull request nobody should merge as it stands, and
	// rejection the last review when that is what asked for changes.
	notReady    bool
	rejection   *store.RunReport
	questions   []harness.BriefedQuestion
	answerHere  bool
	doneOnMerge bool
	// takenBack is a pull request whose changes were all undone again.
	takenBack bool
	// answer is the Run that changed nothing and says why.
	answer *store.RunReport
	// readCommit is what the last review read, and newerCommit what the pull
	// request changed to after it. Both are empty when the review covers it.
	readCommit, newerCommit string
	// draft is a pull request the forge lets nobody merge yet.
	draft bool
	// versionBy says who works on this version, when the task has several, and
	// compareAt is where a person compares and chooses them, empty when the
	// deployment names no such place.
	versionBy, compareAt string
	// offered is a draft that a person makes the pull request to go on with
	// by choosing it (ADR-0233).
	offered bool
	// account is what the last author says changed for the people who use the
	// product (ADR-0042). Someone who works in the tracker reads it there.
	account string
}

// everydayAccount is the part of the last writing Run's solution that is
// written for a product owner and a client. The rest is for developers, who
// read it on the pull request.
func everydayAccount(reports []store.RunReport) string {
	for i := len(reports) - 1; i >= 0; i-- {
		if !reports[i].Writes || reports[i].Shadow || strings.TrimSpace(reports[i].Solution) == "" {
			continue
		}
		var lines []string
		for line := range strings.Lines(reports[i].Solution) {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				if len(lines) == 0 {
					continue
				}
				break
			}
			if strings.TrimSpace(line) != "" {
				lines = append(lines, line)
			}
		}
		return oneLine(strings.Join(lines, " "))
	}
	return ""
}

// showsAccount reports whether the notice hands over a pull request a person
// can merge as it stands.
func (n trackerNotice) showsAccount() bool {
	return n.account != "" && n.link != "" && !n.notReady && n.stuck == nil && len(n.questions) == 0 && !n.takenBack
}

// trackerMessage is what the board is told, per terminal state. Pure so the
// wording is table-testable without an embedded Postgres.
func trackerMessage(n trackerNotice) string {
	if n.versionBy != "" {
		by := n.versionBy
		n.versionBy, n.offered = "", n.draft
		message := "**This is the version " + by + ".** Several agents work on this task.\n\n" + trackerMessage(n)
		switch {
		case n.settled != work.StateAwaitingReview || n.link == "" || n.takenBack:
			return message
		case n.offered:
			return message + howToChoose(n.compareAt)
		}
		return message + "\nMerge the version you want. Ploeg then stops the other versions and closes their pull requests.\n"
	}
	if n.answer != nil {
		return answerMessage(*n.answer) + runsFooter(n, "")
	}
	if n.closeReason == work.CloseReasonTakenOver {
		return takenOverNotice(n)
	}
	var b strings.Builder
	switch {
	case len(n.questions) > 0:
		writeQuestions(&b, n)
	case n.settled == work.StateStale:
		b.WriteString("Ploeg gave up on this item after repeated failures.\n\n")
	case n.takenBack:
		b.WriteString("Ploeg took back everything its pull request changed. Nothing is left to merge.\n\n")
	case n.settled == work.StateAwaitingReview && n.reviewMissing:
		b.WriteString("Ploeg finished this item, but an agent review of its pull request is missing. Please review it yourself.\n\n")
	case n.settled == work.StateAwaitingReview && n.closeReason == reasonApproved:
		b.WriteString("Ploeg finished this item and an agent approved it. Its pull request is ready for review.\n\n")
	case n.settled == work.StateAwaitingReview:
		b.WriteString("Ploeg finished this item. Its pull request is ready for review.\n\n")
	case n.stuck != nil:
		b.WriteString("Ploeg is stuck on this item and needs a person.\n\n")
	case n.link != "" && n.rejection != nil:
		b.WriteString("Ploeg stopped working on this item, and the last review of its pull request still asks for changes.\n\n")
	case n.link != "" && n.notReady:
		b.WriteString("Ploeg stopped working on this item before its pull request was ready.\n\n")
	case n.link != "":
		// A pull request exists, so the Shift produced work — say so, whatever
		// state the item settled in.
		//
		// This used to key on the state alone, and a CONFIGURED plan settles
		// needs_human on success by design (the last word is "a person is
		// asked to merge"). So every successful multi-Round Shift opened its
		// board comment with "Ploeg stopped working this item" directly above
		// a link to the pull request it had just produced. The state describes
		// who owes the next move; it does not describe how the run went.
		b.WriteString("Ploeg finished this item and opened a pull request.\n\n")
	case n.settled == work.StateDone:
		b.WriteString("Ploeg finished this item without needing to change anything.\n\n")
	default:
		b.WriteString("Ploeg stopped working this item without opening a pull request.\n\n")
	}
	if n.showsAccount() {
		fmt.Fprintf(&b, "**What the agent changed, in its own words:** %s\n\n", untrusted.MarkdownLine(clipped(n.account, maxAccountRunes)))
	}
	why, own := n.why()
	if why != "" {
		fmt.Fprintf(&b, "**Why:** %s\n", untrusted.PlainText(why))
	}
	if n.newerCommit != "" && !n.takenBack {
		fmt.Fprintf(&b, "**Not reviewed by an agent:** what was pushed after commit `%s`, the one the reviewer read. The pull request is at `%s` now.\n",
			short(n.readCommit), short(n.newerCommit))
	}
	if n.stuck != nil && len(n.questions) == 0 && strings.TrimSpace(n.stuck.StuckReason) != "" {
		fmt.Fprintf(&b, "**Could not be done:** %s\n", untrusted.MarkdownLine(clipped(oneLine(n.stuck.StuckReason), maxStuckReasonRunes)))
	}
	if n.stuck == nil && len(n.questions) == 0 && n.rejection != nil && strings.TrimSpace(n.rejection.Summary) != "" {
		fmt.Fprintf(&b, "**The review says:** %s\n", untrusted.MarkdownLine(clipped(oneLine(n.rejection.Summary), maxStuckReasonRunes)))
	}
	switch {
	case n.link != "" && len(n.questions) > 0:
		fmt.Fprintf(&b, "\n**Pull request (not finished):** %s\n", n.link)
	case n.link != "" && n.stuck != nil:
		fmt.Fprintf(&b, "**Pull request (partial work):** %s\n", n.link)
		b.WriteString("\nThe pull request holds partial work and does not complete this item. Decide what happens to the rest before anyone merges it.\n")
	case n.link != "" && n.notReady:
		fmt.Fprintf(&b, "**Pull request (not ready):** %s\n", n.link)
		b.WriteString("\nDo not merge it as it is. Read what is still open on the pull request, then take over its branch, or make this task clearer, take Ploeg's account off it and assign it again.\n")
	case n.takenBack:
		fmt.Fprintf(&b, "**Pull request (empty):** %s\n", n.link)
		b.WriteString("\nClose the pull request, and this task if you need nothing else. Otherwise say in a comment what you want, take Ploeg's account off the task and assign it again.\n")
	case n.link != "" && n.offered:
		fmt.Fprintf(&b, "**Pull request:** %s\n", n.link)
		b.WriteString("\nIt is a draft until a person chooses it.\n")
	case n.link != "":
		fmt.Fprintf(&b, "**Pull request:** %s\n", n.link)
		if n.draft {
			b.WriteString("\nIt is a draft, so nobody can merge it yet. Mark it as ready when it is.\n")
		}
		b.WriteString("\nPlease review and merge — the agents never merge their own work.\n")
	case n.stuck != nil && len(n.questions) == 0:
		b.WriteString("\nThere is no pull request for this task. Solve this first or change the task, then take Ploeg's account off it and assign it again.\n")
	case len(n.questions) == 0:
		b.WriteString("\nNo pull request was opened.\n")
	}
	// Ploeg's part ends at the pull request; the item's does not. See the
	// SetStatus comment above.
	switch {
	case n.stuck != nil || n.takenBack || len(n.questions) > 0 || n.link == "" && n.settled != work.StateDone:
	case n.doneOnMerge && n.link != "":
		b.WriteString("\nPloeg marks this task done when the pull request is merged.\n")
	default:
		b.WriteString("\nThis task stays open until it is in production and its first telemetry has been seen.\n")
	}
	return b.String() + runsFooter(n, own)
}

func howToChoose(compareAt string) string {
	where := "in the application you follow this work in"
	if compareAt != "" {
		where = "at " + compareAt
	}
	return "\nCompare the versions and choose the one to go on with " + where +
		". Ploeg then takes the draft mark off its pull request, stops the other versions and closes theirs.\n"
}

func writeQuestionList(b *strings.Builder, questions []harness.BriefedQuestion) {
	for _, q := range questions {
		fmt.Fprintf(b, "**Question %s** from %s in round %d: %s\n\n", q.ID, q.Role, q.Round, untrusted.PlainText(clipped(oneLine(q.Text), maxQuestionMessageRunes)))
		writeOptions(b, q)
	}
}

// writeOptions lists the answers a person can choose from, numbered so that a
// comment can name one, and then what the question rests on.
func writeOptions(b *strings.Builder, q harness.BriefedQuestion) {
	for i, o := range q.Options {
		fmt.Fprintf(b, "%d. **%s**", i+1, untrusted.PlainText(oneLine(o.Answer)))
		if o.Advised {
			b.WriteString(" (advised)")
		}
		if consequence := oneLine(o.Consequence); consequence != "" {
			b.WriteString(" " + untrusted.PlainText(consequence))
		}
		b.WriteString("\n")
	}
	if len(q.Options) > 0 {
		b.WriteString("\n")
	}
	if background := oneLine(q.Background); background != "" {
		fmt.Fprintf(b, "Background: %s\n\n", untrusted.PlainText(background))
	}
}

// writeQuestionsToAPerson leaves out the ids, Roles and rounds: a comment
// answers every question at once, and who reads it knows none of them.
func writeQuestionsToAPerson(b *strings.Builder, questions []harness.BriefedQuestion) {
	for i, q := range questions {
		number := ""
		if len(questions) > 1 {
			number = fmt.Sprintf(" %d", i+1)
		}
		fmt.Fprintf(b, "**Question%s:** %s\n\n", number, untrusted.PlainText(clipped(oneLine(q.Text), maxQuestionMessageRunes)))
		writeOptions(b, q)
	}
}

func writeWhyItStopped(b *strings.Builder, stuck *store.RunReport) {
	if stuck != nil && strings.TrimSpace(stuck.StuckReason) != "" {
		fmt.Fprintf(b, "**Why it stopped:** %s\n\n", untrusted.PlainText(clipped(oneLine(stuck.StuckReason), maxStuckReasonRunes)))
	}
}

func writeQuestions(b *strings.Builder, n trackerNotice) {
	b.WriteString("Ploeg needs an answer before it can go on with this item.\n\n")
	if n.answerHere {
		writeQuestionsToAPerson(b, n.questions)
		writeWhyItStopped(b, n.stuck)
		b.WriteString("Answer in a comment on this task, then take Ploeg's account off the task and assign it again. The next run reads every comment people wrote here since this question.\n")
		return
	}
	writeQuestionList(b, n.questions)
	writeWhyItStopped(b, n.stuck)
	b.WriteString("Answer each question by its id through Ploeg's operator API or the application you follow this work in, then resume the Work Item. A comment on this task is not read as an answer.\n")
}

const maxStuckReasonRunes = 500

// maxAccountRunes leaves room for the three sentences the author is asked for
// and what it says is not done.
const maxAccountRunes = 1000

func clipped(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}

func stuckRun(reports []store.RunReport) *store.RunReport {
	var stuck *store.RunReport
	for i := range reports {
		if reports[i].Outcome == string(work.OutcomeStuck) && !reports[i].Shadow && !reports[i].HandedOver {
			stuck = &reports[i]
		}
	}
	return stuck
}

// writeFindingItems lists a reader's findings by id (ADR-0121), so the
// writer's answers on the thread can be read against them.
func writeFindingItems(b *strings.Builder, items []harness.ReviewFinding) {
	if len(items) == 0 {
		return
	}
	b.WriteString("\n\n#### Findings\n")
	for _, f := range items {
		fmt.Fprintf(b, "\n- `%s`", f.ID)
		if f.Severity != "" {
			fmt.Fprintf(b, " (%s)", f.Severity)
		}
		fmt.Fprintf(b, " **%s**", untrusted.MarkdownLine(f.Title))
		if f.Path != "" {
			at := oneLine(f.Path)
			if f.Line > 0 {
				at += fmt.Sprintf(":%d", f.Line)
			}
			b.WriteString(" in " + untrusted.MarkdownCode(at))
		}
		if body := strings.TrimSpace(f.Body); body != "" {
			b.WriteString("\n\n  ")
			b.WriteString(strings.ReplaceAll(untrusted.MarkdownQuote(body), "\n", "\n  "))
		}
	}
}

// writeFindingAnswers lists a writer's answers to the findings it was
// briefed with (ADR-0121).
func writeFindingAnswers(b *strings.Builder, answers []harness.FindingAnswer) {
	if len(answers) == 0 {
		return
	}
	b.WriteString("\n\n#### Answers to the review\n")
	for _, a := range answers {
		fmt.Fprintf(b, "\n- `%s`: %s", a.FindingID, strings.ReplaceAll(a.Status, "_", " "))
		if reason := strings.TrimSpace(a.Reason); reason != "" {
			fmt.Fprintf(b, " — %s", untrusted.MarkdownLine(reason))
		}
	}
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
