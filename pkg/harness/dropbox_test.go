package harness

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestMergeDropBox_DeliveryClaimsNeverSurvive(t *testing.T) {
	for _, outcome := range []work.Outcome{work.OutcomePROpened, work.OutcomePRUpdated} {
		box := OutcomeReport{
			Outcome: outcome, Summary: "opened PR #123",
			Links:            []string{"https://forge/other/repo/pulls/123"},
			Checkpoint:       &work.Checkpoint{Phase: "pr_opened", Branch: "elsewhere", PRURL: "https://forge/other/repo/pulls/123"},
			FailureReason:    string(work.FailureBudget),
			Verification:     &Verification{Result: VerificationPassed},
			Delivery:         &Delivery{Repository: "other/repo", Branch: "elsewhere", Observed: DeliveryOpened, Number: 123},
			Findings:         "- reviewed",
			Verdict:          VerdictApprove,
			Problem:          "the bug",
			Solution:         "the fix",
			CreatedWorkItems: []CreatedWorkItem{createdEntry(work.CreatedSplit)},
		}
		got := MergeDropBox(OutcomeReport{}, box)
		if got.Outcome != "" || len(got.Links) != 0 || got.Checkpoint != nil || got.FailureReason != "" ||
			got.Verification != nil || got.Delivery != nil {
			t.Errorf("%s: delivery claims survived the drop box: %+v", outcome, got)
		}
		if got.Findings != box.Findings || got.Verdict != box.Verdict || got.Problem != box.Problem ||
			got.Solution != box.Solution || len(got.CreatedWorkItems) != 1 {
			t.Errorf("%s: the agent's own report was lost: %+v", outcome, got)
		}
	}

	stuck := MergeDropBox(OutcomeReport{}, OutcomeReport{Outcome: work.OutcomeStuck, Summary: "blocked", StuckReason: "no access",
		Links: []string{"https://forge/other/repo/pulls/123"}, FailureReason: string(work.FailureBudget)})
	if stuck.Outcome != work.OutcomeStuck || stuck.StuckReason != "no access" || len(stuck.Links) != 0 || stuck.FailureReason != "" {
		t.Errorf("a stuck drop box = %+v, want stuck with its reason and no links or failure reason", stuck)
	}
}

func TestMergeDropBox_LearningsSurvive(t *testing.T) {
	learned := []Learning{
		{Type: "Pitfall", Title: "Registry pulls time out", Body: "Retry with the mirror."},
		{Type: "Convention", Title: "Migrations are numbered", Body: "Take the next free number."},
	}
	got := MergeDropBox(OutcomeReport{Outcome: work.OutcomeNoChangeNeeded}, OutcomeReport{Learnings: learned})
	if len(got.Learnings) != 2 || got.Learnings[0].Title != learned[0].Title || got.Learnings[1].Title != learned[1].Title {
		t.Fatalf("the agent's learnings did not survive the drop box: %+v\n"+
			"every adapter returns through MergeDropBox, so losing them here makes ADR-0066's review channel inert", got.Learnings)
	}

	kept := MergeDropBox(OutcomeReport{Learnings: learned[:1]}, OutcomeReport{Problem: "p"})
	if len(kept.Learnings) != 1 {
		t.Errorf("an empty drop box erased the adapter's own learnings: %+v", kept.Learnings)
	}
}

// ADR-0121: an agent's blackboard entries survive the merge, and a malformed
// entry costs only itself.
func TestMergeDropBox_KeepsValidBlackboardEntries(t *testing.T) {
	box := OutcomeReport{
		FindingItems:    []ReviewFinding{{Title: "ok"}, {Title: ""}},
		FindingAnswers:  []FindingAnswer{{FindingID: "f1-1", Status: AnswerFixed}, {FindingID: "f1-2", Status: AnswerDisagree}},
		Questions:       []Question{{ID: "q9-9", To: AskPerson, Text: "which?"}, {To: "team", Text: "x"}},
		QuestionAnswers: []QuestionAnswer{{QuestionID: "q1-1", Answer: "yes"}},
	}
	got := MergeDropBox(OutcomeReport{Outcome: "failed", Summary: "adapter"}, box)
	if len(got.FindingItems) != 1 || len(got.FindingAnswers) != 1 || len(got.Questions) != 1 || len(got.QuestionAnswers) != 1 {
		t.Fatalf("merged = %+v", got)
	}
	if got.Questions[0].ID != "" {
		t.Fatalf("an agent cannot choose a question id: %+v", got.Questions[0])
	}
	if err := ValidateBlackboard(got); err != nil {
		t.Fatalf("merged report fails the contract: %v", err)
	}
}

func TestReadDropBox_ReadsAReportUpToTheLimit(t *testing.T) {
	path := DropBoxPath(t.TempDir(), "ploeg-1")
	if report, err := ReadDropBox(path); err != nil || report.Outcome != "" {
		t.Fatalf("a missing drop box = %+v, %v; want no signal and no error", report, err)
	}

	head, tail := `{"verdict":"approve","findings":"`, `"}`
	findings := strings.Repeat("a", MaxDropBoxBytes-len(head)-len(tail))
	if err := os.WriteFile(path, []byte(head+findings+tail), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := ReadDropBox(path)
	if err != nil || report.Verdict != VerdictApprove || len(report.Findings) != len(findings) {
		t.Fatalf("a report of exactly the limit = verdict %q, %d bytes of findings, %v", report.Verdict, len(report.Findings), err)
	}

	for _, content := range []string{"not json", `["approve"]`, `"approve"`, " \n"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadDropBox(path); err == nil {
			t.Fatalf("a drop box holding %q was read as a report", content)
		}
	}
}

// ADR-0121: an agent's mistake costs one entry. A reviewer that writes a line
// as a range still asked for changes.
func TestReadDropBox_AMistypedValueCostsOnlyThatValue(t *testing.T) {
	got := readWritten(t, `{"outcome":"no_change_needed","verdict":"request_changes","findings":"The total is wrong.",
		"findingItems":[{"title":"Total is wrong","path":"src/cart.js","line":"14-20"}],"links":"none"}`)
	if got.Verdict != VerdictRequestChanges || got.Findings != "The total is wrong." {
		t.Fatalf("the review was lost with the mistyped line: %+v", got)
	}
	merged := MergeDropBox(OutcomeReport{}, got)
	if len(merged.FindingItems) != 1 || merged.FindingItems[0].Title != "Total is wrong" || merged.FindingItems[0].Line != 0 {
		t.Fatalf("finding items = %+v; want the finding without its line", merged.FindingItems)
	}
}

func TestReadDropBox_AQuestionInAnotherShapeReachesAPerson(t *testing.T) {
	got := readWritten(t, `{"problem":"No sourdough.","questions":[
		"Is it new?",
		{"question":"Is the VAT 9%?"},
		{"to":"product owner","text":"Which price?"},
		{"to":"reviewer","text":"Is the id right?"},
		{"to":"person","text":" "},
		{"to":"person","text":"`+strings.Repeat("é", MaxQuestionTextLen+1)+`"}]}`)
	want := []Question{
		{To: AskPerson, Text: "Is it new?"},
		{To: AskPerson, Text: "Is the VAT 9%?"},
		{To: AskPerson, Text: "Which price?"},
		{To: AskReviewer, Text: "Is the id right?"},
		{To: AskPerson, Text: strings.Repeat("é", MaxQuestionTextLen-1) + "…"},
	}
	if got.Problem != "No sourdough." || !reflect.DeepEqual(got.Questions, want) {
		t.Fatalf("problem %q, questions = %+v", got.Problem, got.Questions)
	}
	if merged := MergeDropBox(OutcomeReport{}, got); len(merged.Questions) != len(want) || ValidateBlackboard(merged) != nil {
		t.Fatalf("ploegd would refuse or lose a question: %+v", merged.Questions)
	}
}

func readWritten(t *testing.T, content string) OutcomeReport {
	t.Helper()
	path := DropBoxPath(t.TempDir(), "ploeg-1")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := ReadDropBox(path)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestReadDropBox_LineBreaksInAStringAreRead(t *testing.T) {
	got := readWritten(t, "{\"verdict\":\"request_changes\",\"findings\":\"The \\\"free\\\" text is wrong.\nSay\twhen it starts.\",\n\"findingItems\":[{\"title\":\"Wrong date\"}]}")
	if got.Verdict != VerdictRequestChanges || got.Findings != "The \"free\" text is wrong.\nSay\twhen it starts." || len(got.FindingItems) != 1 {
		t.Fatalf("report = %+v", got)
	}
}

func TestReadDropBox_ACodeFenceAroundTheReportIsIgnored(t *testing.T) {
	got := readWritten(t, "```json\n{\"verdict\":\"approve\",\"findings\":\"Good.\"}\n```\n")
	if got.Verdict != VerdictApprove || got.Findings != "Good." {
		t.Fatalf("report = %+v", got)
	}
}

// ploegd refuses a verdict outside the contract, and the whole review with it:
// the reviewer then starts again and is paid twice.
func TestReadDropBox_AVerdictInOtherWordsCountsAsTheOneItMeans(t *testing.T) {
	for written, want := range map[string]string{
		"approve":           VerdictApprove,
		"Approved":          VerdictApprove,
		"request_changes":   VerdictRequestChanges,
		"REQUEST CHANGES":   VerdictRequestChanges,
		"changes_requested": VerdictRequestChanges,
		"changes-requested": VerdictRequestChanges,
		"requested_changes": VerdictRequestChanges,
		"rejected":          VerdictRequestChanges,
	} {
		got := readWritten(t, `{"verdict":"`+written+`","findings":"The total is wrong."}`)
		if got.Verdict != want || got.Findings != "The total is wrong." {
			t.Errorf("verdict %q was read as %q with findings %q", written, got.Verdict, got.Findings)
		}
	}
}

// The first report was written by a 9B model that found a real mistake in a
// change. Its outcome was dropped as unknown, so nothing sent the work back.
func TestReadDropBox_AVerdictWrittenAsTheOutcomeIsTheVerdict(t *testing.T) {
	for name, tc := range map[string]struct{ written, verdict string }{
		"rejection":              {`{"outcome":"request_changes","summary":"No comma.","findings":"The comma is missing."}`, VerdictRequestChanges},
		"approval":               {`{"outcome":"approved","summary":"No comma.","findings":"The comma is missing."}`, VerdictApprove},
		"the verdict field wins": {`{"outcome":"approve","verdict":"request_changes","summary":"No comma.","findings":"The comma is missing."}`, VerdictRequestChanges},
		"a known outcome":        {`{"outcome":"no_change_needed","verdict":"approve","summary":"No comma.","findings":"The comma is missing."}`, VerdictApprove},
	} {
		for adapter, concluded := range map[string]OutcomeReport{
			"nothing":           {},
			"no change, a word": {Outcome: work.OutcomeNoChangeNeeded, Summary: "Finished."},
		} {
			got := MergeDropBox(concluded, readWritten(t, tc.written))
			if got.Verdict != tc.verdict || got.Outcome != work.OutcomeNoChangeNeeded || got.Summary != "No comma." || got.Findings != "The comma is missing." {
				t.Errorf("%s, where the adapter concluded %s: report = %+v", name, adapter, got)
			}
		}
	}
}

func TestReadDropBox_AnUnknownVerdictGoesToAPersonWithTheReview(t *testing.T) {
	got := readWritten(t, `{"verdict":"needs work","findings":"The total is wrong."}`)
	if got.Verdict != "" || got.Findings != "The agent gave the verdict \"needs work\", which Ploeg does not know, so a person decides.\n\nThe total is wrong." {
		t.Fatalf("report = %+v", got)
	}
	long := readWritten(t, `{"verdict":"`+strings.Repeat("é", 5_000)+`"}`)
	if n := len([]rune(long.Findings)); long.Verdict != "" || n > 300 {
		t.Fatalf("an unknown verdict of 5,000 characters gives verdict %q and %d characters of findings", long.Verdict, n)
	}
	if none := readWritten(t, `{"verdict":" ","findings":"Good."}`); none.Verdict != "" || none.Findings != "Good." {
		t.Fatalf("an empty verdict is no verdict: %+v", none)
	}
}

// A review that vanishes reads as a review with no remarks, so a report whose
// JSON is broken keeps its words. A rejection in it counts, an approval does
// not.
func TestReadDropBox_ABrokenReportKeepsItsWords(t *testing.T) {
	for name, tc := range map[string]struct{ written, verdict string }{
		"rejection":         {`{"verdict": "request_changes", "findings": "The text says "open" too early"}`, VerdictRequestChanges},
		"other word":        {`{"verdict": "changes_requested", "findings": "The text says "open" too early"}`, VerdictRequestChanges},
		"as the outcome":    {`{"outcome": "request_changes", "findings": "The text says "open" too early"}`, VerdictRequestChanges},
		"after the outcome": {`{"outcome": "no_change_needed", "verdict": "request_changes", "findings": "The text says "open" too early"}`, VerdictRequestChanges},
		"approval":          {`{"verdict": "approve", "findings": "The text says "open" on time"}`, ""},
		"cut off":           {`{"findings": "The text says`, ""},
	} {
		got := readWritten(t, tc.written)
		if got.Verdict != tc.verdict || !strings.HasSuffix(got.Findings, tc.written) || got.Outcome != "" {
			t.Errorf("%s: report = %+v", name, got)
		}
	}
	long := readWritten(t, "{"+strings.Repeat("é", maxBrokenReport))
	if n := len([]rune(long.Findings)); n > maxBrokenReport+200 || !strings.HasSuffix(long.Findings, "é…") {
		t.Errorf("a long broken report keeps %d characters", n)
	}
}

// Both reports were written by a 9B model asked for the account of a change.
func TestABrokenReportKeepsTheAccountOfTheChange(t *testing.T) {
	for name, tc := range map[string]struct{ written, problem, solution string }{
		"the lines for developers as a text of their own": {
			`{"problem": "The till does not show the costs yet.", "solution": "The shop shows the costs. Not done: the till.", "### For developers\n- Added a line"}`,
			"The till does not show the costs yet.", "The shop shows the costs. Not done: the till."},
		"a text that is not closed": {
			`{"problem": "The \"fee\" is hidden.\n\n### For developers\n- Nothing shows it.\n\n"solution": "The shop
shows it.\n\n"}`,
			"The \"fee\" is hidden.\n\n### For developers\n- Nothing shows it.", "The shop\nshows it."},
		"no account": {`{"summary": "none", "x"}`, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "outcome.json")
			if err := os.WriteFile(path, []byte(tc.written), 0o600); err != nil {
				t.Fatal(err)
			}
			report, err := ReadDropBox(path)
			if err != nil {
				t.Fatal(err)
			}
			if report.Problem != tc.problem || report.Solution != tc.solution {
				t.Errorf("problem %q, solution %q, want %q and %q", report.Problem, report.Solution, tc.problem, tc.solution)
			}
			if !strings.Contains(report.Findings, "not valid JSON") {
				t.Errorf("nobody is told that the report is broken: %q", report.Findings)
			}
		})
	}
}

// The first report was written by a 9B model asked to stop with a question.
// Without its question nobody learns why the work stopped.
func TestABrokenReportKeepsWhyTheWorkStoppedAndWhatIsAsked(t *testing.T) {
	question := []Question{{To: AskPerson, Text: "Also for \"pick-up\"\norders?"}}
	for name, tc := range map[string]struct {
		written, reason string
		outcome         work.Outcome
		questions       []Question
	}{
		"a reason that is not closed": {
			`{"outcome": "stuck", "stuckReason": "Nobody says which orders pay the fee.\n\nquestions": [{"to": "person", "text": "Also for \"pick-up\"
orders?"}]}`, "Nobody says which orders pay the fee.", work.OutcomeStuck, question},
		"a finding is no question": {
			`{"outcome": "stuck", "stuckReason": "The code is gone.", "findingItems": [{"text": "Nothing is here", "path": "a.go"}], "questions": [{"to": "me", "text": "Where?"}], "x"}`,
			"The code is gone.", work.OutcomeStuck, nil},
		"stuck without a reason": {`{"outcome": "stuck", "questions": [{"to": "person", "text": "Also for \"pick-up\"\norders?"}], "x"}`, "", "", question},
		"options to choose from": {
			`{"outcome": "stuck", "stuckReason": "Two readings.", "questions": [{"to": "person", "text": "Which fields?", "background": "FilterField", "options": [{"answer": "Teams", "consequence": "Nothing
changes.", "advised": true}, {"answer": "All"}]}, {"to": "reviewer", "text": "Cache?"}], "x"}`, "Two readings.", work.OutcomeStuck,
			[]Question{{To: AskPerson, Text: "Which fields?", Background: "FilterField", Options: []QuestionOption{{Answer: "Teams", Consequence: "Nothing\nchanges.", Advised: true}, {Answer: "All"}}},
				{To: AskReviewer, Text: "Cache?"}}},
		"options that cannot be read": {
			`{"outcome": "stuck", "stuckReason": "Two readings.", "questions": [{"to": "person", "text": "Which fields?", "options": [{"answer": "Teams"}, {"answer": "All]}], "x"}`,
			"Two readings.", work.OutcomeStuck, []Question{{To: AskPerson, Text: "Which fields?"}}},
		"another outcome": {`{"outcome": "no_change_needed", "stuckReason": "None", "x"}`, "", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := readWritten(t, tc.written)
			if got.Outcome != tc.outcome || got.StuckReason != tc.reason || !reflect.DeepEqual(got.Questions, tc.questions) {
				t.Errorf("outcome %q, reason %q, questions %+v", got.Outcome, got.StuckReason, got.Questions)
			}
			if !strings.Contains(got.Findings, "not valid JSON") {
				t.Errorf("nobody is told that the report is broken: %q", got.Findings)
			}
		})
	}
}

func TestAPersonChoosesFromTheAnswersARunOffers(t *testing.T) {
	for name, tc := range map[string]struct {
		written string
		want    Question
	}{
		"answers with what follows": {`{"to": "person", "text": "Which?", "background": "a.go", "options": [{"answer": " A ", "consequence": "stays", "advised": true}, {"answer": "B"}]}`,
			Question{To: AskPerson, Text: "Which?", Background: "a.go", Options: []QuestionOption{{Answer: "A", Consequence: "stays", Advised: true}, {Answer: "B"}}}},
		"answers as plain text": {`{"to": "person", "text": "Which?", "options": ["A", "B"]}`,
			Question{To: AskPerson, Text: "Which?", Options: []QuestionOption{{Answer: "A"}, {Answer: "B"}}}},
		"advice for every answer is none": {`{"to": "person", "text": "Which?", "options": [{"answer": "A", "advised": true}, {"answer": "B", "advised": true}]}`,
			Question{To: AskPerson, Text: "Which?", Options: []QuestionOption{{Answer: "A"}, {Answer: "B"}}}},
		"a single answer goes into the question": {`{"to": "person", "text": "Go on?", "options": [{"answer": "Yes", "consequence": "it ships"}]}`,
			Question{To: AskPerson, Text: "Go on? (1) Yes: it ships"}},
	} {
		t.Run(name, func(t *testing.T) {
			report, err := DecodeReport([]byte(`{"questions": [` + tc.written + `]}`))
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Questions) != 1 || !reflect.DeepEqual(report.Questions[0], tc.want) {
				t.Fatalf("questions = %+v, want %+v", report.Questions, tc.want)
			}
			if err := ValidateBlackboard(report); err != nil {
				t.Errorf("ploegd refuses it: %v", err)
			}
		})
	}
}
