package shiftengine

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

// usageReportMarker identifies the one report comment on a pull request.
// Refresh is find-by-marker then edit, so a lost comment id can never cause a
// second copy (design D2).
const usageReportMarker = "<!-- ploeg:usage-report -->"

// ReportLinks are the optional links the usage report offers under "Where to
// dig deeper". Each is a URL template the deployment configures; Ploeg knows
// nothing about the systems behind them. "{id}" stands for the Work Item id,
// "{team}" for the Team and "{run}" for the Run's gateway alias, each escaped
// for a query value. A link whose template is empty, or whose placeholder has
// no value, is left out, and no configured link omits the section.
type ReportLinks struct {
	// WorkItem links one Work Item, for example in an operator console.
	WorkItem string
	// TeamDashboard links a dashboard filtered to the Shift's Team.
	TeamDashboard string
	// RunDashboard links the usage of the Run behind the report.
	RunDashboard string
	// SpendDashboard links spend across Runs.
	SpendDashboard string
}

// usageReportInput is everything the report renders. It is read from state
// Ploeg already records; rendering is pure — no clock, no network, no store.
type usageReportInput struct {
	Shift    store.ShiftUsage
	Ledger   store.ShiftLedger
	TraceID  string // writing Run's alias ploeg-<12hex>; "" if none
	Evidence Evidence
	Checks   ForgeChecks
	// Links carries the optional dashboard bases.
	Links ReportLinks
	// SentBackByReview is set when a request for changes on this pull
	// request starts its agents again.
	SentBackByReview bool
	// SentBackByComment is set when Ploeg hears every comment on this pull
	// request, so one that starts with /ploeg starts its agents too.
	SentBackByComment bool
	// Task is the tracker's task this pull request was made for, as a link;
	// "" when there is none a person can open.
	Task string
	// Follow is the link that follows this Work Item, shown at the top; "" in
	// a repository that is not private.
	Follow string
}

// Evidence is the writing Run's verification as stored; the zero value means
// the report renders "not recorded".
type Evidence struct {
	Result string // e.g. "passed", "failed (go test ./...)", "incomplete (...)", "unknown"
	Commit string // the verified commit; "" when absent
	Dirty  bool   // the working tree had uncommitted changes when the checks ran
	// Historical is true when Result and Commit come from the prose of a Run
	// stored before ploegd kept only the worker's record: unverified text.
	Historical bool
}

// ForgeChecks is the forge's CI on the pull request's head when the report was
// written; the zero value means the forge reported none.
type ForgeChecks struct {
	State   provider.CommitState
	Commit  string
	Failing []string
	// Weakened names what the pull request itself changes about its checks,
	// whether or not the forge reported any.
	Weakened []string
	// Unwanted is what the pull request adds that rarely belongs in a
	// repository.
	Unwanted unwantedFiles
}

// money formats a US dollar amount for the report:
// "US$ 0,06" — a space after US$, and a decimal comma with a dot as the
// thousands separator (nl-NL). Hand-rolled rather than locale-dependent so
// rendering is pure and identical on every host.
func money(v float64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	// Round half-up to cents, then split.
	cents := int64(v*100 + 0.5)
	whole := cents / 100
	frac := cents % 100
	s := groupThousands(strconv.FormatInt(whole, 10)) + "," + fmt.Sprintf("%02d", frac)
	if neg {
		s = "-" + s
	}
	return "US$ " + s
}

// tokenCount formats an integer with dot thousands separators (nl-NL).
func tokenCount(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := groupThousands(strconv.FormatInt(n, 10))
	if neg {
		s = "-" + s
	}
	return s
}

// groupThousands inserts a dot every three digits, left to right.
func groupThousands(s string) string {
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	first := len(s) % 3
	if first > 0 {
		b.WriteString(s[:first])
	}
	for i := first; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// runModels joins a Run's models, or a dash when none were recorded.
func runModels(models []string) string {
	if len(models) == 0 {
		return "—"
	}
	sorted := append([]string(nil), models...)
	sort.Strings(sorted)
	return strings.Join(sorted, ", ")
}

// verdict renders a reading Run's verdict; writers carry none.
func verdict(v string) string {
	switch v {
	case harness.VerdictApprove:
		return "approve"
	case harness.VerdictRequestChanges:
		return "request changes"
	}
	return "—"
}

// outcomeOrDash renders an Outcome, tolerating the cancelled Run's empty one.
func outcomeOrDash(o string) string {
	if strings.TrimSpace(o) == "" {
		return "cancelled"
	}
	return o
}

// runRow is one Run's line in the per-Run table.
func runRow(r store.RunUsage) string {
	cost := "unavailable"
	if r.HasUsage {
		cost = money(r.CostUSD)
		if !r.Settled() {
			cost += " (provisional)"
		}
	}
	tokens := "unavailable"
	if r.HasUsage {
		tokens = tokenCount(r.InputTokens) + " / " + tokenCount(r.OutputTokens)
		if !r.Settled() {
			tokens += " (provisional)"
		}
	}
	writer := "no"
	if r.Writes {
		writer = "yes"
	}
	role, v := r.Role, verdict(r.Verdict)
	if r.Shadow {
		role, v = r.Role+" (shadow)", "recorded, not shown"
	}
	return fmt.Sprintf("| %s | %d | %s | %s | %s | %s | %s | %s | %s | %s |\n",
		role, r.Round, writer, outcomeOrDash(r.Outcome), v,
		runModels(r.Models), tokens, cost, duration(r.Duration), accountState(r))
}

// duration renders how long a Run ran, or a dash when it was not recorded.
func duration(d time.Duration) string {
	if d <= 0 {
		return "—"
	}
	return d.Round(time.Second).String()
}

// accountState names the managed account's state, or a dash for a Run that has
// none (a reading Run mints no account, ADR-0013).
func accountState(r store.RunUsage) string {
	if r.AccountState == "" {
		return "—"
	}
	return r.AccountState
}

// usageReport renders the one body. The person who reviews the pull request
// reads it first, so it opens with what they need to judge the change, and
// folds away the Runs, the money and the dashboards. Pure: no clock, no
// network, no store.
func usageReport(in usageReportInput) string {
	var b strings.Builder
	b.WriteString(usageReportMarker + "\n\n")
	b.WriteString("### Ploeg report\n\n")
	if in.Task != "" {
		b.WriteString("Made for the task " + in.Task + ".\n\n")
	}
	if in.Follow != "" {
		fmt.Fprintf(&b, "**[Follow this work](%s)**: the Runs, what they did and what they cost.\n\n", in.Follow)
	}
	b.WriteString(unwantedSection(in.Checks.Unwanted))
	b.WriteString(weakenedSection(in.Checks.Weakened))
	b.WriteString(forgeChecksSection(in.Checks))
	b.WriteString(evidenceSection(in.Evidence))
	b.WriteString("\nAn agent's words about tests are its own claim. The lines above are what Ploeg read itself.\n")
	if in.SentBackByReview {
		b.WriteString("\n" + howToSendBack(in.SentBackByComment) + "\n")
	}
	b.WriteString("\n" + spendSection(in))
	b.WriteString("\n<sub>Posted by Ploeg and updated in place.</sub>\n")
	return b.String()
}

// howToSendBack tells a reviewer what starts an agent on their feedback. A
// forge that reports reviews only never tells Ploeg about a loose comment.
func howToSendBack(byComment bool) string {
	if byComment {
		return "To have something changed or explained, start a comment with `/ploeg`, on a line or on the whole pull request, or choose \"Request changes\" on this pull request: an agent starts and gets everything you wrote. Any other comment starts nobody and gets no answer."
	}
	return "To have something changed, choose \"Request changes\" on this pull request: an agent starts and gets your comments. A comment alone starts nobody and gets no answer."
}

// spendSection folds the Runs, their cost and the links behind one line that
// says how many ran and what they spent.
func spendSection(in usageReportInput) string {
	u := in.Shift
	ledger := in.Ledger
	if ledger == (store.ShiftLedger{}) {
		ledger = u.Ledger
	}
	settled := !slices.ContainsFunc(u.Runs, func(r store.RunUsage) bool { return !r.Settled() })

	var b strings.Builder
	fmt.Fprintf(&b, "<details>\n<summary>What ran and what it cost: %s, %s of %s", countOf(len(u.Runs), "Run"), money(ledger.Spent), money(ledger.Budget))
	if !settled {
		b.WriteString(" (provisional)")
	}
	b.WriteString("</summary>\n\n")
	if settled {
		b.WriteString("_Settled._\n\n")
	} else {
		b.WriteString("_Costs marked **provisional** until the settlement sweep reconciles each Run's inference account._\n\n")
	}

	b.WriteString("| Run | Round | Wrote | Outcome | Verdict | Models billed | Prompt / completion tokens | Cost | Duration | Account |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	if len(u.Runs) == 0 {
		b.WriteString("| _no finished Runs_ |  |  |  |  |  |  |  |  |  |\n")
	}
	for _, r := range u.Runs {
		b.WriteString(runRow(r))
	}

	b.WriteString("\n**Shift totals**\n\n")
	fmt.Fprintf(&b, "- Authorized: %s\n", money(ledger.Budget))
	fmt.Fprintf(&b, "- Spent: %s\n", money(ledger.Spent))
	fmt.Fprintf(&b, "- Reserved: %s\n", money(ledger.Reserved))
	fmt.Fprintf(&b, "- Remaining: %s\n", money(ledger.Remaining()))
	fmt.Fprintf(&b, "- Rounds used: %d\n", u.Round)
	if strings.TrimSpace(u.CloseReason) != "" {
		fmt.Fprintf(&b, "- Close reason: %s\n", u.CloseReason)
	}
	if in.TraceID != "" {
		fmt.Fprintf(&b, "- Trace alias: `%s`\n", in.TraceID)
	}
	links := in.Links
	if in.Follow != "" {
		links.WorkItem = ""
	}
	if links := linksSection(links, u, in.TraceID); links != "" {
		b.WriteString("\n" + links)
	}
	b.WriteString("\n</details>\n")
	return b.String()
}

func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// evidenceSection states what Ploeg observed of the writing Run's
// verification. When none was recorded it says so plainly and names no commit.
func evidenceSection(ev Evidence) string {
	var b strings.Builder
	if strings.TrimSpace(ev.Result) == "" {
		b.WriteString("Verification: not recorded — Ploeg ran no check of its own on this change.\n")
		return b.String()
	}
	if ev.Historical {
		fmt.Fprintf(&b, "Verification (historical prose, not a worker record): %s, unverified\n", untrusted.MarkdownLine(ev.Result))
		if ev.Commit != "" {
			fmt.Fprintf(&b, "\nCommit named in that prose (unverified): `%s`\n", ev.Commit)
		}
		b.WriteString("\nThis Run was stored before Ploeg kept only the worker's own check record, so this text is not evidence that the checks passed.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Verification: %s\n", untrusted.MarkdownLine(ev.Result))
	if ev.Commit != "" {
		fmt.Fprintf(&b, "\nCommit verified: `%s`\n", ev.Commit)
	}
	if ev.Dirty {
		b.WriteString("\nThe working tree had uncommitted changes when the checks ran, so the result may not match the pushed commit.\n")
	}
	b.WriteString("\nThe full verification output is in the writing Run's findings comment on this pull request.\n")
	return b.String()
}

func forgeChecksSection(c ForgeChecks) string {
	said := ""
	switch {
	case c.State == "":
		return ""
	case c.State == provider.CommitSuccess:
		said = "passed"
	case c.State == provider.CommitPending:
		said = "still running"
	default:
		said = "failed"
	}
	if len(c.Failing) > 0 {
		names := make([]string, 0, len(c.Failing))
		for _, name := range c.Failing {
			names = append(names, untrusted.MarkdownLine(name))
		}
		said += ", red: " + strings.Join(names, ", ")
	}
	return fmt.Sprintf("Checks on the forge: %s at `%s` when this report was last updated.\n\n", said, short(c.Commit))
}

// unwantedSection warns about files a person takes out before the merge. A
// credential stays readable in the branch's history after its file is gone.
func unwantedSection(files unwantedFiles) string {
	var b strings.Builder
	if len(files.Secrets) > 0 {
		b.WriteString("**This pull request adds what looks like a password or key.** Look at " + strings.Join(files.Secrets, ", ") +
			". If it is a real one, replace it where it was issued: it stays in the history of this branch after the file is gone.\n\n")
	}
	if len(files.Installed) > 0 {
		b.WriteString("**This pull request adds installed packages.** They rarely belong in a repository: " + strings.Join(files.Installed, ", ") + ".\n\n")
	}
	return b.String()
}

// weakenedSection warns that a green result says less than it seems to.
func weakenedSection(weakened []string) string {
	if len(weakened) == 0 {
		return ""
	}
	return "**This pull request changes its own checks.** Read these files before you trust a green result: " + strings.Join(weakened, ", ") + ".\n\n"
}

// linksSection renders the configured report links. It returns "" (omitting
// the section) when no link applies.
func linksSection(links ReportLinks, u store.ShiftUsage, alias string) string {
	values := map[string]string{"{team}": strings.TrimSpace(u.Team), "{run}": strings.TrimSpace(alias)}
	if u.WorkItemID > 0 {
		values["{id}"] = fmt.Sprint(u.WorkItemID)
	}
	entries := []struct{ label, template string }{
		{"Team dashboard", links.TeamDashboard},
		{"This Run's usage", links.RunDashboard},
		{"Spend dashboard", links.SpendDashboard},
		{"This Work Item", links.WorkItem},
	}
	var lines []string
	for _, entry := range entries {
		if href, ok := fillLink(entry.template, values); ok {
			lines = append(lines, fmt.Sprintf("- [%s](%s)\n", entry.label, href))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "**Where to dig deeper**\n\n" + strings.Join(lines, "")
}

// fillLink replaces each placeholder in template with its escaped value. It
// reports false for an empty template or a placeholder without a value.
func fillLink(template string, values map[string]string) (string, bool) {
	template = strings.TrimSpace(template)
	if template == "" {
		return "", false
	}
	for _, placeholder := range []string{"{id}", "{team}", "{run}"} {
		if !strings.Contains(template, placeholder) {
			continue
		}
		value := values[placeholder]
		if value == "" {
			return "", false
		}
		template = strings.ReplaceAll(template, placeholder, url.QueryEscape(value))
	}
	return template, true
}

// --- evidence parsing -------------------------------------------------------

var (
	// A summary marker the worker appends to a writing Run's Summary:
	// "[Ploeg verification passed]", "[Ploeg verification failed: <cmd>]" or
	// "[Ploeg verification incomplete: <reason>]".
	verificationSummaryRe = regexp.MustCompile(`\[Ploeg verification ([^\]]*)\]`)
	// The commit sentence the worker writes into the verification section.
	verificationCommitRe = regexp.MustCompile("commit `([0-9a-f]+)`")
)

// parseEvidence derives the writing Run's verification from the Shift's
// reports. It takes the LAST Run that wrote — the one whose commit is at the
// branch tip. Its structured Verification, when present, is the whole answer;
// agent-written prose cannot change it. A Run ploegd stored with the current
// evidence version and no record has no verification, whatever its prose
// says. Only a Run stored before that falls back to the prose the worker
// appended, marked Historical. It returns the zero Evidence when there is no
// writing Run or it carries no verification at all, which the report renders
// as "not recorded" rather than a blank that could read as a pass.
func parseEvidence(reports []store.RunReport) Evidence {
	for i := len(reports) - 1; i >= 0; i-- {
		r := reports[i]
		if !r.Writes {
			continue
		}
		if r.Verification != nil {
			return structuredEvidence(*r.Verification)
		}
		if r.EvidenceVersion >= store.CurrentEvidenceVersion {
			return Evidence{}
		}
		return legacyEvidence(r)
	}
	return Evidence{}
}

func structuredEvidence(v harness.Verification) Evidence {
	ev := Evidence{Commit: v.Commit, Dirty: v.Dirty}
	switch v.Result {
	case harness.VerificationPassed:
		ev.Result = "passed"
	case harness.VerificationFailed:
		ev.Result = "failed"
		if c, ok := v.FailedCheck(); ok {
			ev.Result = "failed (" + c.Command + ")"
		}
	case harness.VerificationIncomplete:
		ev.Result = "incomplete"
		if strings.TrimSpace(v.Stopped) != "" {
			ev.Result = "incomplete (" + strings.TrimSpace(v.Stopped) + ")"
		}
	default:
		ev.Result = "unknown"
	}
	return ev
}

// legacyEvidence reads a Run reported by a worker that sent no structured
// record. The worker appended its marker to the end of the summary and its
// section to the end of the findings, so the last of each is its own.
func legacyEvidence(r store.RunReport) Evidence {
	at := strings.LastIndex(r.Findings, verificationHeading)
	if at < 0 {
		return Evidence{}
	}
	section := r.Findings[at:]
	ev := Evidence{Dirty: strings.Contains(section, "The working tree had uncommitted changes"), Historical: true}
	if m := verificationSummaryRe.FindAllStringSubmatch(r.Summary, -1); m != nil {
		ev.Result = describeVerification(m[len(m)-1][1])
	}
	if ev.Result == "" {
		ev.Result = "unknown"
	}
	if m := verificationCommitRe.FindStringSubmatch(section); m != nil {
		ev.Commit = m[1]
	}
	return ev
}

// verificationHeading is the marker the worker writes; it must match
// pkg/worker's verificationHeading byte for byte.
const verificationHeading = "### Ploeg verification"

// describeVerification turns the marker's tail into a readable result.
func describeVerification(tail string) string {
	tail = strings.TrimSpace(tail)
	switch {
	case tail == "passed":
		return "passed"
	case strings.HasPrefix(tail, "failed:"):
		return "failed (" + strings.TrimSpace(strings.TrimPrefix(tail, "failed:")) + ")"
	case strings.HasPrefix(tail, "incomplete:"):
		return "incomplete (" + strings.TrimSpace(strings.TrimPrefix(tail, "incomplete:")) + ")"
	}
	return tail
}

// traceAlias is the writing Run's alias, the identifier the Run Explorer
// filters on. It returns "" when no writing Run carries an account alias.
func traceAlias(runs []store.RunUsage) string {
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Writes && runs[i].Alias != "" {
			return runs[i].Alias
		}
	}
	return ""
}
