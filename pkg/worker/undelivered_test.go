package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// A 9B model committed its work, never pushed it and ended its turn. The
// commit went away with the checkout, and a person was asked what to do about
// a hash they could not reach. The agent is asked once, in the same session.
func TestAWriterIsAskedOnceToDeliverWhatItLeftBehind(t *testing.T) {
	const commits = `
      printf 'func main() {}\n' >> main.go
      git checkout -q -b ` + writerBranch + ` >&2 && git commit -qam 'add main' >&2`
	const pushes = `
      git push -q origin HEAD:refs/heads/` + writerBranch + ` >&2`
	for name, tc := range map[string]struct {
		branchExists bool
		pulls        pullListing
		first        string
		again        string
		prompts      int
		asks         string
		outcome      work.Outcome
	}{
		"a commit it did not push": {pulls: pullsForPushedBranch, first: commits, again: pushes,
			prompts: 2, asks: "Your work has not been delivered", outcome: work.OutcomePROpened},
		"a file it did not commit": {pulls: pullsForPushedBranch, first: `printf 'func main() {}\n' >> main.go`,
			again: `git commit -qam 'add main' >&2` + pushes, prompts: 2, asks: "uncommitted path(s): main.go", outcome: work.OutcomePROpened},
		"a second round it did not push": {branchExists: true, pulls: pullsForPushedBranch,
			first: `git fetch -q origin ` + writerBranch + ` >&2 && git checkout -q -b ` + writerBranch + ` FETCH_HEAD >&2; printf 'func main() {}\n' >> main.go`,
			again: `git commit -qam 'add main' >&2` + pushes, prompts: 2, asks: "Your work has not been delivered", outcome: work.OutcomePRUpdated},
		"a change it takes back": {pulls: pullsForPushedBranch, first: `printf 'func main() {}\n' >> main.go`,
			again: `git checkout -q main.go >&2`, prompts: 2, asks: "undo it and", outcome: work.OutcomeNoChangeNeeded},
		"a pull request it did not open": {pulls: pullsNone, first: commits + pushes, again: `:`,
			prompts: 2, asks: "Your pull request is missing", outcome: work.OutcomeStuck},
		"it is asked no more than once": {pulls: pullsForPushedBranch, first: commits, again: `:`,
			prompts: 2, asks: "Your work has not been delivered", outcome: work.OutcomeStuck},
		"delivered work": {pulls: pullsForPushedBranch, first: commits + pushes, again: `:`,
			prompts: 1, outcome: work.OutcomePROpened},
		"nothing changed": {pulls: pullsForPushedBranch, first: `:`, again: `:`,
			prompts: 1, outcome: work.OutcomeNoChangeNeeded},
		"an agent that says it is stuck": {pulls: pullsForPushedBranch,
			first:   commits + `; printf '%s' '{"outcome":"stuck","stuckReason":"which price?"}' > "$PLOEG_OUTCOME_FILE"`,
			again:   `:`,
			prompts: 1, outcome: work.OutcomeStuck},
	} {
		t.Run(name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "prompts")
			logs := `
      printf '%s\n' "$line" >> '` + log + `'
      `
			forge := newWriterForge(t, tc.branchExists, tc.pulls)
			report := runIsolatedWriter(t, forge, acpAgentInTurns(t, editToolCall+logs+tc.first, logs+tc.again))
			raw, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			prompts := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(prompts) != tc.prompts || !strings.Contains(prompts[len(prompts)-1], tc.asks) {
				t.Fatalf("%d prompts, want %d, the last with %q: %s", len(prompts), tc.prompts, tc.asks, prompts[len(prompts)-1])
			}
			if report.Outcome != tc.outcome {
				t.Errorf("outcome = %s, want %s: %+v", report.Outcome, tc.outcome, report)
			}
		})
	}
}

func TestAWriterIsNotAskedToRepeatARefusedPush(t *testing.T) {
	log := filepath.Join(t.TempDir(), "prompts")
	forge := newWriterForge(t, false, pullsNone)
	hook := "#!/bin/sh\necho 'no pushes today' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(forge.bare, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	logs := `
      printf '%s\n' "$line" >> '` + log + `'`
	report := runIsolatedWriter(t, forge, acpAgentInTurns(t, editToolCall+logs+`
      printf 'func main() {}\n' >> main.go
      git commit -qam 'add main' >&2; git push -q origin HEAD:refs/heads/`+writerBranch+` >&2`, logs))
	raw, _ := os.ReadFile(log)
	if n := strings.Count(strings.TrimSpace(string(raw)), "\n") + 1; n != 1 || report.Outcome != work.OutcomeStuck {
		t.Errorf("%d prompts and outcome %s, want 1 and stuck", n, report.Outcome)
	}
}
