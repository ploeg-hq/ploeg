package claudecode

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
)

func recorded(t *testing.T, during func(*transcript.Recorder)) []transcript.Entry {
	t.Helper()
	var entries []transcript.Entry
	rec := transcript.New(func(_ context.Context, batch []transcript.Entry) error {
		entries = append(entries, batch...)
		return nil
	}, transcript.Options{Thoughts: true, FlushInterval: time.Hour})
	during(rec)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	rec.Close(ctx)
	return entries
}

func shown(entries []transcript.Entry) []string {
	var lines []string
	for _, e := range entries {
		switch e.Kind {
		case transcript.KindToolCall:
			lines = append(lines, fmt.Sprintf("%s %s: %s [%s] %v", e.ToolKind, e.Status, e.Title, e.Input, e.Paths))
		case transcript.KindToolOutput:
			lines = append(lines, "returned: "+e.Text)
		case transcript.KindPlan:
			lines = append(lines, fmt.Sprintf("plan: %v", e.Plan))
		default:
			lines = append(lines, string(e.Kind)+": "+e.Text)
		}
	}
	return lines
}

func assertShown(t *testing.T, entries []transcript.Entry, want []string) {
	t.Helper()
	if got := shown(entries); !slices.Equal(got, want) {
		t.Errorf("the transcript shows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// testdata/session.jsonl is what Claude Code 2.1.358 printed for a scripted
// model, without the lines about the session itself.
func TestRun_ASessionThatIsToldNothingShowsEveryStepInTheTranscript(t *testing.T) {
	session, err := os.ReadFile(filepath.Join("testdata", "session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var report harness.OutcomeReport
	entries := recorded(t, func(rec *transcript.Recorder) {
		report, err = runFakeClaude(t.Context(), t, fakeClaude{stdout: string(session)}, func(env *harness.RunEnv) { env.Transcript = rec })
	})
	if err != nil {
		t.Fatal(err)
	}
	assertShown(t, entries, []string{
		"thought: I look at the file first.",
		"message: I read the file first.",
		"read in_progress: Read [/work/shop/a.txt] [/work/shop/a.txt]",
		"read completed: Read [/work/shop/a.txt] [/work/shop/a.txt]",
		"returned: 1\tone\n2\ttwo\n3\tthree\n4\t",
		"edit in_progress: Edit [/work/shop/a.txt] [/work/shop/a.txt]",
		"execute in_progress: Show the file [cat a.txt; exit 3] []",
		"edit completed: Edit [/work/shop/a.txt] [/work/shop/a.txt]",
		"returned: edit /work/shop/a.txt\n@@ line 2: -1 +1 @@\n-two\n+TWO",
		"execute failed: Show the file [cat a.txt; exit 3] []",
		"returned: Exit code 3\none\nTWO\nthree",
		"edit in_progress: Write [/work/shop/b.txt] [/work/shop/b.txt]",
		"edit completed: Write [/work/shop/b.txt] [/work/shop/b.txt]",
		"returned: new file /work/shop/b.txt\n@@ line 1: -0 +2 @@\n+new\n+file",
		"think in_progress: Look around [SUBAGENT say hi] []",
		"execute in_progress: Bash [echo sub] []",
		"execute in_progress: bg [sleep 1; echo bg] []",
		"execute completed: Bash [echo sub] []",
		"returned: sub",
		"read in_progress: Skill [nope] []",
		"read failed: Skill [nope] []",
		"returned: Unknown skill: nope",
		"think completed: Look around [SUBAGENT say hi] []",
		"returned: hi from sub",
		"message: All done.\n\nAll done.",
		"execute completed: bg [sleep 1; echo bg] []",
		`returned: Background command "bg" completed (exit code 0)`,
		"message: All done.",
	})
	u := report.Usage
	if u == nil || u.ToolCalls == nil || *u.ToolCalls != 8 || u.ToolCallsByKind["execute"] != 3 || u.ToolCallsByKind["edit"] != 2 {
		t.Fatalf("usage = %+v, want the session's 8 tool calls", u)
	}
	if *u.Turns != 15 || u.InputTokens != 140 || u.CostUSD != 0.002799999999999999 {
		t.Errorf("usage = %+v, want the sum of the session's three turns", u)
	}
}

func TestRun_ASessionThatIsToldThingsShowsItsStepsInTheTranscript(t *testing.T) {
	entries := recorded(t, func(rec *transcript.Recorder) {
		c := &conversation{prompt: "SECRET TICKET BODY", inbox: harness.NewInbox(), transcriber: newTranscriber(rec)}
		envelope, _ := converseWith(t, c, func(s *session) {
			prompt, _ := s.reads()
			s.prints(fmt.Sprintf(`{"type":"user","uuid":%q,"isReplay":true,"message":{"role":"user","content":[{"type":"text","text":"SECRET TICKET BODY"}]}}`, prompt.UUID))
			s.prints(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"mcp__board__search","input":{"text":"refund"}}]}}`)
			s.prints(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image"},{"type":"text","text":"two hits"}]}]}}`)
			s.endsATurn(10, 0.1)
			s.reads()
		})
		if envelope.ToolCalls == nil || *envelope.ToolCalls != 1 || envelope.ToolCallsByKind["other"] != 1 {
			t.Errorf("the session's tool calls are %v %v", envelope.ToolCalls, envelope.ToolCallsByKind)
		}
	})
	assertShown(t, entries, []string{
		`other in_progress: mcp__board__search [{"text":"refund"}] []`,
		`other completed: mcp__board__search [{"text":"refund"}] []`,
		"returned: two hits",
	})
}

func TestTranscriber_ATodoListIsThePlan(t *testing.T) {
	entries := recorded(t, func(rec *transcript.Recorder) {
		newTranscriber(rec).record([]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"TodoWrite","input":{"todos":[{"content":"Read","status":"completed"},{"content":"Fix","status":"in_progress"}]}}]}}`))
	})
	if got := shown(entries)[0]; got != "plan: [{Read completed} {Fix in_progress}]" {
		t.Errorf("the transcript starts with %q", got)
	}
}

func TestRenderChange_AnEmptyNewFileAddsNoLines(t *testing.T) {
	if got := renderChange(toolResult{Type: "create", FilePath: "a"}); got != "new file a\n@@ line 1: -0 +0 @@" {
		t.Errorf("shown as %q", got)
	}
}
