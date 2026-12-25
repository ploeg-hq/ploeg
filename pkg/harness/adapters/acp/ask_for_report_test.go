package acp

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// A 9B model ended a 54-minute Run with `echo '{…}' "$PLOEG_OUTCOME_FILE"`,
// without the `>`: it saw its report on the screen, said it was delivered, and
// Ploeg had nothing. The agent is asked once, in the session it worked in.
func TestRun_AsksOnceForAReportThatDidNotArrive(t *testing.T) {
	const asks = "Write your review to the file named by PLOEG_OUTCOME_FILE."
	const review = `{"findings":"the total is one cent off","verdict":"request_changes"}`
	const secondTurn = `n=$((n+1)); [ "$n" -eq 2 ] && `
	for _, tc := range []struct {
		name     string
		prompt   string
		agent    string
		prompts  int
		findings string
		outcome  work.Outcome
	}{
		{"the report comes when asked", asks, secondTurn + `printf '%s' '` + review + `' > "$PLOEG_OUTCOME_FILE"`, 2, "the total is one cent off", work.OutcomeNoChangeNeeded},
		{"text instead of a report is asked for again", asks, `n=$((n+1)); if [ "$n" -eq 1 ]; then echo done > "$PLOEG_OUTCOME_FILE"; else printf '%s' '` + review + `' > "$PLOEG_OUTCOME_FILE"; fi`, 2, "the total is one cent off", work.OutcomeNoChangeNeeded},
		{"it is asked no more than once", asks, `:`, 2, "", work.OutcomeNoChangeNeeded},
		{"a report that is there is not asked for", asks, `printf '%s' '` + review + `' > "$PLOEG_OUTCOME_FILE"`, 1, "the total is one cent off", work.OutcomeNoChangeNeeded},
		{"a Run that was never asked for one", "Say hello.", `:`, 1, "", work.OutcomeNoChangeNeeded},
		{"an agent that dies while writing it still did its work", asks, secondTurn + `exit 7`, 2, "", work.OutcomeNoChangeNeeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := t.TempDir() + "/prompts"
			bin := writeScript(t, fakeAgentScript(`"end_turn"`, `printf '%s\n' "$line" >> '`+log+`'
      `+tc.agent))
			a, err := New("custom", ProfileOverrides{Argv: []string{bin}}, Options{
				PromptTimeout: time.Minute, IdleTimeout: time.Minute, CancelGrace: time.Second, TermGrace: time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			env := testEnv(t)
			env.Prompt = tc.prompt
			report, err := a.Run(context.Background(), testSpec(), env)
			if err != nil {
				t.Fatalf("run error: %v", err)
			}
			raw, _ := os.ReadFile(log)
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(lines) != tc.prompts {
				t.Fatalf("%d prompts, want %d: %s", len(lines), tc.prompts, raw)
			}
			if tc.prompts == 2 && !strings.Contains(lines[1], "Your report did not arrive") {
				t.Errorf("the second prompt does not ask for the report: %s", lines[1])
			}
			if report.Findings != tc.findings || report.Outcome != tc.outcome {
				t.Errorf("report = %q (%s), want %q (%s)", report.Findings, report.Outcome, tc.findings, tc.outcome)
			}
		})
	}
}

func TestRun_DoesNotAskForAReportWhenAPersonTakesOver(t *testing.T) {
	log := t.TempDir() + "/prompts"
	bin := writeScript(t, fakeAgentScript(`"end_turn"`, `printf '%s\n' "$line" >> '`+log+`'`))
	a, err := New("custom", ProfileOverrides{Argv: []string{bin}}, Options{
		PromptTimeout: time.Minute, IdleTimeout: time.Minute, CancelGrace: time.Second, TermGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	env := testEnv(t)
	env.Prompt = "Write to " + harness.DropBoxEnv + "."
	yield := make(chan struct{})
	close(yield)
	env.Yield = yield
	_, _ = a.Run(context.Background(), testSpec(), env)
	raw, _ := os.ReadFile(log)
	if n := strings.Count(string(raw), "session/prompt"); n > 1 {
		t.Errorf("%d prompts after a person took over: %s", n, raw)
	}
}
