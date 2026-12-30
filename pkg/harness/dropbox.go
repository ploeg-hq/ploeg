package harness

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// The drop box: how an agent returns a structured OutcomeReport (ADR-0018).
//
// worker.ComposePrompt tells every reading Run to deliver its review by
// writing JSON to the file named by PLOEG_OUTCOME_FILE. That instruction is
// harness-independent, so honouring it must be too: an adapter that does not
// set the variable and read the file back swallows the review, and — because
// shiftengine.requestsChanges reads agent_runs.verdict — silently makes
// ADR-0017's review loop inert rather than failing visibly.
//
// A writer puts only its problem and solution in the drop box (ADR-0042) and
// may leave it absent, which is why "no file" means "no structured signal"
// and never an error: the forge poll stays the sole ground truth for whether
// a pull request exists (R2).

// DropBoxEnv names the drop box to the agent. The prompt refers to this
// variable by name, so the two must not drift.
const DropBoxEnv = "PLOEG_OUTCOME_FILE"

// DropBoxPath is where an adapter should put the drop box for one run.
//
// RunEnv.ScratchDir is os.TempDir() and shared per process, so the name
// carries the trace id — two runs in one container must not collide, and a
// run that dies before writing must not inherit its predecessor's report.
func DropBoxPath(scratchDir, traceID string) string {
	return filepath.Join(scratchDir, "outcome-"+safeSuffix(traceID)+".json")
}

// MaxDropBoxBytes is the largest report the worker reads from the drop box.
// ploegd accepts no larger outcome.
const MaxDropBoxBytes = 8 << 20

// ErrNotRegularFile means an agent left something other than a file where
// the worker reads one.
var ErrNotRegularFile = errors.New("not a regular file")

// OpenAgentFile opens a file the agent can replace at any moment. It follows
// no symlink, never waits on a named pipe, and returns ErrNotRegularFile for
// anything that is not a regular file.
func OpenAgentFile(path string) (*os.File, error) {
	f, err := openWithoutFollowing(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("open %s: %w", path, ErrNotRegularFile)
	}
	return f, nil
}

// ReadDropBox reads the report an agent wrote. An empty path or a missing
// file is "no structured signal": the zero report, no error. A drop box that
// is not a regular file, or holds more than MaxDropBoxBytes, is never read
// into memory; the report is then stuck, so a person looks at the Run. A
// report whose JSON is broken comes back as findings in the agent's own words.
func ReadDropBox(path string) (OutcomeReport, error) {
	if path == "" {
		return OutcomeReport{}, nil
	}
	f, err := OpenAgentFile(path)
	switch {
	case os.IsNotExist(err):
		return OutcomeReport{}, nil
	case errors.Is(err, ErrNotRegularFile):
		return refusedDropBox("it is not a regular file"), nil
	case err != nil:
		return OutcomeReport{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxDropBoxBytes+1))
	if err != nil {
		return OutcomeReport{}, err
	}
	if len(b) > MaxDropBoxBytes {
		return refusedDropBox(fmt.Sprintf("it is larger than %d bytes", MaxDropBoxBytes)), nil
	}
	report, err := ReadReport(b)
	if err != nil {
		return OutcomeReport{}, fmt.Errorf("decode %s: %w", path, err)
	}
	return report, nil
}

// ReadReport reads a report as an agent wrote it: with a Markdown fence around
// it, with line breaks in its strings, or with JSON so broken that only its
// words can be kept. Text that is no JSON object at all is an error.
func ReadReport(b []byte) (OutcomeReport, error) {
	b = withoutCodeFence(b)
	report, err := DecodeReport(b)
	if err == nil || !bytes.HasPrefix(b, []byte("{")) {
		return report, err
	}
	if repaired, err := DecodeReport(escapeLineBreaksInStrings(b)); err == nil {
		return repaired, nil
	}
	return brokenReport(b), nil
}

// PullRequestText is the title and the description an agent wrote for a pull
// request that Ploeg opens for it. Each is empty when the report has none.
func PullRequestText(report []byte) (title, description string) {
	report = withoutCodeFence(report)
	if !json.Valid(report) {
		report = escapeLineBreaksInStrings(report)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(report, &fields) != nil {
		return "", ""
	}
	text := func(name string) string {
		var s string
		_ = json.Unmarshal(fields[name], &s)
		return strings.TrimSpace(s)
	}
	title, _, _ = strings.Cut(text("title"), "\n")
	return clipText(title, MaxPullRequestTitleLen), text("description")
}

// MaxPullRequestTitleLen is the longest title every forge accepts.
const MaxPullRequestTitleLen = 255

// AskForReport is the prompt an adapter that can take a further turn sends
// when an agent finished without leaving a report Ploeg can read. A model
// that writes `echo '{…}' "$PLOEG_OUTCOME_FILE"`, without the `>`, sees its
// report on the screen and believes it was delivered. It returns nothing when
// the report is there, or when the agent was never asked for one.
func AskForReport(prompt, path string) string {
	if path == "" || !strings.Contains(prompt, DropBoxEnv) {
		return ""
	}
	wrong := ""
	info, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		wrong = "does not exist"
	case err != nil:
		return ""
	case info.Mode().IsRegular() && info.Size() == 0:
		wrong = "is empty"
	default:
		if _, err := ReadDropBox(path); err == nil {
			return ""
		}
		wrong = "does not hold a JSON object"
	}
	return fmt.Sprintf(`# Your report did not arrive

The file named by the %[1]s environment variable %[2]s, so
nobody can read what you did or found. Printing the report is not enough.

Write it now, with the fields your instructions name, and do nothing else:
change no other file, commit nothing and push nothing. Run one command of
exactly this form:

cat > "$%[1]s" <<'REPORT'
{"outcome": "...", "summary": "..."}
REPORT

Then run cat "$%[1]s" and check that it shows your report.
`, DropBoxEnv, wrong)
}

// withoutCodeFence drops the Markdown fence some agents write around JSON.
func withoutCodeFence(b []byte) []byte {
	b = bytes.TrimSpace(b)
	fence, body, found := bytes.Cut(b, []byte("\n"))
	if !found || !bytes.HasPrefix(fence, []byte("```")) {
		return b
	}
	return bytes.TrimSpace(bytes.TrimSuffix(body, []byte("```")))
}

// verdictInText finds the verdict in a report that is not valid JSON, also
// where the agent wrote it as the outcome.
var verdictInText = regexp.MustCompile(`"(?:verdict|outcome)"\s*:\s*"([^"]*)"`)

// maxBrokenReport bounds what a person and the next Run are shown of a report
// Ploeg could not read.
const maxBrokenReport = 20_000

// brokenReport keeps the words of a report whose JSON is broken as its
// findings, because a review that vanishes reads as a review with no remarks.
// A rejection in it counts and sends the work back. An approval does not: a
// person decides on a review Ploeg could not read.
func brokenReport(b []byte) OutcomeReport {
	text := []rune(strings.TrimSpace(strings.ToValidUTF8(string(b), "�")))
	if len(text) > maxBrokenReport {
		text = append(text[:maxBrokenReport-1], '…')
	}
	report := OutcomeReport{Findings: "The agent's report is not valid JSON, so Ploeg shows it as the agent wrote it:\n\n" + string(text)}
	for _, m := range verdictInText.FindAllSubmatch(b, -1) {
		if writtenVerdict(string(m[1])) == VerdictRequestChanges {
			report.Verdict = VerdictRequestChanges
		}
	}
	report.Problem = textInBrokenReport(problemInText, b)
	report.Solution = textInBrokenReport(solutionInText, b)
	report.Questions = questionsInBrokenReport(b)
	if reason := stuckReasonInBrokenReport(b); reason != "" {
		report.Outcome, report.StuckReason = work.OutcomeStuck, reason
	}
	return report
}

// stuckInText and stuckReasonInText find a report of work that cannot go on.
// Unlike an approval it counts in a report that is not valid JSON: it stops
// the agents and calls a person.
var (
	stuckInText       = regexp.MustCompile(`"outcome"\s*:\s*"stuck"`)
	stuckReasonInText = regexp.MustCompile(`"stuckReason"\s*:\s*("(?:[^"\\]|\\.)*")`)
	nextFieldInText   = regexp.MustCompile(`\s*\n\s*(?:questions|summary|problem|solution|findings)$`)
)

// stuckReasonInBrokenReport is "" unless the agent wrote that it is stuck and
// why. An agent that forgets to close the reason runs into the name of the
// next field, which is no part of it.
func stuckReasonInBrokenReport(b []byte) string {
	if !stuckInText.Match(b) {
		return ""
	}
	return nextFieldInText.ReplaceAllString(textInBrokenReport(stuckReasonInText, b), "")
}

// objectInText finds the objects that hold no other object, as a question
// without options is. questionWithOptions finds a question up to its options,
// and the options themselves when their own JSON can be told apart.
var (
	objectInText        = regexp.MustCompile(`\{[^{}]*\}`)
	questionWithOptions = regexp.MustCompile(`(\{[^{}]*?),\s*"options"\s*:\s*(\[(?:[^\[\]{}]|\{[^{}]*\})*\])?`)
)

// questionsInBrokenReport reads the questions whose own JSON is sound. Only an
// object that names an addressee Ploeg knows is one: a finding has a text too.
func questionsInBrokenReport(b []byte) []Question {
	type found struct {
		at     int
		object json.RawMessage
	}
	var all []found
	keep := func(at int, object []byte) bool {
		object = escapeLineBreaksInStrings(object)
		var entry struct {
			To string `json:"to"`
		}
		if json.Unmarshal(object, &entry) != nil || !ValidQuestionTo(entry.To) {
			return false
		}
		all = append(all, found{at, object})
		return true
	}
	for _, span := range objectInText.FindAllIndex(b, -1) {
		keep(span[0], b[span[0]:span[1]])
	}
	for _, m := range questionWithOptions.FindAllSubmatchIndex(b, -1) {
		asked := string(b[m[2]:m[3]])
		if m[4] >= 0 && keep(m[0], []byte(asked+`,"options":`+string(b[m[4]:m[5]])+"}")) {
			continue
		}
		keep(m[0], []byte(asked+"}"))
	}
	slices.SortStableFunc(all, func(x, y found) int { return cmp.Compare(x.at, y.at) })
	written := make([]json.RawMessage, len(all))
	for i, f := range all {
		written[i] = f.object
	}
	return questionsFrom(written)
}

// problemInText and solutionInText find a writer's account in a report that
// is not valid JSON. A small model often writes the lines for developers as a
// string of their own, or forgets to close the text before them, and the
// account is what a person reads before they open the pull request (ADR-0042).
var (
	problemInText  = regexp.MustCompile(`"problem"\s*:\s*("(?:[^"\\]|\\.)*")`)
	solutionInText = regexp.MustCompile(`"solution"\s*:\s*("(?:[^"\\]|\\.)*")`)
)

func textInBrokenReport(field *regexp.Regexp, b []byte) string {
	m := field.FindSubmatch(b)
	if m == nil {
		return ""
	}
	var text string
	if json.Unmarshal(escapeLineBreaksInStrings(m[1]), &text) != nil {
		return ""
	}
	return strings.TrimSpace(text)
}

// escapeLineBreaksInStrings repairs the mistake agents make most in a report
// they write by hand: a text over several lines whose line breaks and tabs
// stand in the JSON string as they are.
func escapeLineBreaksInStrings(b []byte) []byte {
	out := make([]byte, 0, len(b)+16)
	inString, escaped := false, false
	for _, c := range b {
		switch {
		case !inString:
			inString = c == '"'
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			inString = false
		case c == '\n':
			out = append(out, '\\', 'n')
			continue
		case c == '\r':
			out = append(out, '\\', 'r')
			continue
		case c == '\t':
			out = append(out, '\\', 't')
			continue
		}
		out = append(out, c)
	}
	return out
}

// writtenVerdict reads the verdict an agent wrote. The forges call the same
// two decisions "approved" and "changes requested", so an agent writes those
// words too. It returns "" for a word that is neither.
func writtenVerdict(word string) string {
	switch strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(strings.TrimSpace(word))) {
	case VerdictApprove, "approved":
		return VerdictApprove
	case VerdictRequestChanges, "requested_changes", "changes_requested", "reject", "rejected":
		return VerdictRequestChanges
	}
	return ""
}

// maxQuotedVerdict bounds how much of an unknown verdict a person is shown.
const maxQuotedVerdict = 100

// withKnownVerdict keeps a review whose verdict is a word Ploeg does not
// know. The findings then say so and a person decides, because ploegd refuses
// a report with such a verdict and the whole review would be lost with it.
func withKnownVerdict(report OutcomeReport) OutcomeReport {
	written := []rune(strings.TrimSpace(report.Verdict))
	report.Verdict = writtenVerdict(report.Verdict)
	if report.Verdict != "" || len(written) == 0 {
		return report
	}
	if len(written) > maxQuotedVerdict {
		written = append(written[:maxQuotedVerdict-1], '…')
	}
	report.Findings = strings.TrimSpace(fmt.Sprintf("The agent gave the verdict %q, which Ploeg does not know, so a person decides.\n\n%s", string(written), report.Findings))
	return report
}

// withVerdictFromOutcome keeps the verdict of a reviewer that wrote it as the
// outcome. Ploeg drops an outcome it does not know, so the decision that sends
// the work back would be lost while its findings stand. The outcome becomes the
// one every finished review has.
func withVerdictFromOutcome(report OutcomeReport) OutcomeReport {
	verdict := writtenVerdict(string(report.Outcome))
	if verdict == "" {
		return report
	}
	report.Outcome = work.OutcomeNoChangeNeeded
	if strings.TrimSpace(report.Verdict) == "" {
		report.Verdict = verdict
	}
	return report
}

// DecodeReport reads what an agent wrote. A value of the wrong type, such as
// a line written as "14-20", costs that value and nothing else: a reviewer's
// verdict beside it must not be lost with it (ADR-0121). A verdict in other
// words, or in the place of the outcome, counts as the one it means.
func DecodeReport(b []byte) (OutcomeReport, error) {
	var report OutcomeReport
	var mistyped *json.UnmarshalTypeError
	if err := json.Unmarshal(b, &report); err != nil && (!errors.As(err, &mistyped) || mistyped.Field == "") {
		return OutcomeReport{}, err
	}
	report.Questions = writtenQuestions(b)
	return withKnownVerdict(withVerdictFromOutcome(report)), nil
}

// writtenQuestions reads the questions of a report whose JSON is sound. An
// agent asks because it must not guess, so a question goes to a person rather
// than being dropped when it is written as plain text or names no addressee
// Ploeg knows.
func writtenQuestions(b []byte) []Question {
	var written struct {
		Questions []json.RawMessage `json:"questions"`
	}
	_ = json.Unmarshal(b, &written)
	return questionsFrom(written.Questions)
}

func questionsFrom(written []json.RawMessage) []Question {
	var out []Question
	for _, raw := range written {
		var entry struct {
			To         string            `json:"to"`
			Text       string            `json:"text"`
			Question   string            `json:"question"`
			Options    []json.RawMessage `json:"options"`
			Background string            `json:"background"`
		}
		if json.Unmarshal(raw, &entry.Text) != nil {
			_ = json.Unmarshal(raw, &entry)
		}
		if strings.TrimSpace(entry.Text) == "" {
			entry.Text = entry.Question
		}
		if strings.TrimSpace(entry.Text) == "" {
			continue
		}
		if !ValidQuestionTo(entry.To) {
			entry.To = AskPerson
		}
		q := Question{To: entry.To, Text: clipText(entry.Text, MaxQuestionTextLen), Background: clipText(entry.Background, MaxBackgroundLen)}
		q.Options = writtenOptions(entry.Options)
		if len(q.Options) > 0 && validateOptions(q.Options) != nil {
			q.Text = clipText(q.Text+optionsAsText(q.Options), MaxQuestionTextLen)
			q.Options = nil
		}
		out = append(out, q)
	}
	return out
}

// writtenOptions reads the answers a Run offers. One written as plain text is
// an answer without a consequence, and advice for several answers is none.
func writtenOptions(written []json.RawMessage) []QuestionOption {
	var out []QuestionOption
	advised := 0
	for _, raw := range written {
		var o QuestionOption
		if json.Unmarshal(raw, &o.Answer) != nil {
			_ = json.Unmarshal(raw, &o)
		}
		o.Answer, o.Consequence = strings.TrimSpace(o.Answer), clipText(o.Consequence, MaxConsequenceLen)
		if o.Answer == "" {
			continue
		}
		if o.Advised {
			advised++
		}
		out = append(out, o)
	}
	if advised > 1 {
		for i := range out {
			out[i].Advised = false
		}
	}
	return out
}

// optionsAsText keeps answers the contract refuses, such as a fifth one, in
// the words of the question.
func optionsAsText(options []QuestionOption) string {
	var b strings.Builder
	for i, o := range options {
		fmt.Fprintf(&b, " (%d) %s", i+1, o.Answer)
		if o.Consequence != "" {
			b.WriteString(": " + o.Consequence)
		}
	}
	return b.String()
}

func clipText(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit-1]) + "…"
}

func refusedDropBox(reason string) OutcomeReport {
	return OutcomeReport{
		Outcome:     work.OutcomeStuck,
		Summary:     "the agent's outcome report was refused",
		StuckReason: "Ploeg did not read the outcome report the agent left, because " + reason + ". Look at what the Run did before you start it again.",
	}
}

// cannotBeDone is the summary of a stuck report that gave only its reason.
const cannotBeDone = "the work cannot be done as asked"

// MergeDropBox layers what an agent reported onto what the adapter concluded.
//
// The split is deliberate and is the whole of the precedence rule:
//
//   - Findings, Verdict, Problem, Solution, CreatedWorkItems, Learnings and
//     the blackboard fields (FindingItems, FindingAnswers, Questions,
//     QuestionAnswers, CommentAnswers; ADR-0121) are the agent's to report and ALWAYS
//     survive; a blackboard entry the contract refuses is dropped alone.
//     ploegd applies the Team's limits to created work; the worker caps
//     learnings and withholds any that carry a credential (ADR-0066). A run that produced a review and
//     then failed its shutdown handshake still did the review, and dropping
//     it loses work that was actually done.
//   - Outcome and Summary fill in only where the adapter concluded nothing,
//     and never with pr_opened or pr_updated. An adapter that saw no change
//     cannot tell "nothing had to change" from "this cannot be done", so a
//     stuck report with a reason stands there. Where both conclude that nothing
//     had to change, the agent's summary says why, and the adapter knows only
//     the agent's last words. A writing Run reports no summary, so there its
//     solution says why.
//     An adapter that classified a launch failure, a lost lease or a watchdog
//     timeout has structured evidence the agent does not, and an agent must
//     never be able to overwrite that by writing a cheerful file.
//   - Links, Checkpoint, FailureReason, Verification and Delivery are never
//     taken from the drop box: they are facts the worker observes (ADR-0059).
//   - Usage prefers the agent's own accounting when the adapter has none.
//
// StuckReason rides with Outcome, so R4 (a stuck outcome always carries a
// reason) holds however the two halves combine.
func MergeDropBox(base, box OutcomeReport) OutcomeReport {
	if strings.TrimSpace(box.Findings) != "" {
		base.Findings = box.Findings
	}
	if box.Verdict != "" {
		base.Verdict = box.Verdict
	}
	if strings.TrimSpace(box.Problem) != "" {
		base.Problem = box.Problem
	}
	if strings.TrimSpace(box.Solution) != "" {
		base.Solution = box.Solution
	}
	if len(box.CreatedWorkItems) > 0 {
		base.CreatedWorkItems = box.CreatedWorkItems
	}
	if len(box.Learnings) > 0 {
		base.Learnings = box.Learnings
	}
	box, _ = SanitizeBlackboard(box)
	if len(box.FindingItems) > 0 {
		base.FindingItems = box.FindingItems
	}
	if len(box.FindingAnswers) > 0 {
		base.FindingAnswers = box.FindingAnswers
	}
	if len(box.Questions) > 0 {
		base.Questions = box.Questions
	}
	if len(box.QuestionAnswers) > 0 {
		base.QuestionAnswers = box.QuestionAnswers
	}
	if len(box.CommentAnswers) > 0 {
		base.CommentAnswers = box.CommentAnswers
	}
	if base.Outcome == "" && box.Outcome != "" && !box.Outcome.AssertsDelivery() {
		base.Outcome = box.Outcome
		if base.Summary == "" {
			base.Summary = box.Summary
		}
		if base.StuckReason == "" {
			base.StuckReason = box.StuckReason
		}
	}
	if base.Outcome == work.OutcomeNoChangeNeeded && box.Outcome == work.OutcomeStuck && strings.TrimSpace(box.StuckReason) != "" {
		base.Outcome, base.StuckReason, base.Summary = box.Outcome, box.StuckReason, cannotBeDone
		if strings.TrimSpace(box.Summary) != "" {
			base.Summary = box.Summary
		}
	}
	if agreed := base.Outcome == work.OutcomeNoChangeNeeded && box.Outcome == base.Outcome; agreed && strings.TrimSpace(box.Summary) != "" {
		base.Summary = box.Summary
	} else if account := accountForPeople(box.Solution); base.Outcome == work.OutcomeNoChangeNeeded && box.Outcome == "" && account != "" {
		base.Summary = account
	}
	if base.Usage == nil && box.Usage != nil {
		base.Usage = box.Usage
	}
	return base
}

// accountForPeople is the part of a writing Run's solution written in everyday
// words, before its section for developers.
func accountForPeople(solution string) string {
	account, _, _ := strings.Cut(solution, "### For developers")
	return strings.TrimSpace(account)
}

// safeSuffix keeps a trace id usable as a filename.
func safeSuffix(s string) string {
	if s == "" {
		return "run"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, s)
}
