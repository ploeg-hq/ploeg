package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestWhatTheAgentLeftInItsHomeDoesNotDecideTheVerification(t *testing.T) {
	for name, tc := range map[string]struct{ leaves, check string }{
		"a file in its home directory": {leaves: `touch "$HOME/.toolrc"`, check: `test -e "$HOME/.toolrc"`},
		"a temporary file":             {leaves: `touch "$TMPDIR/passed-before"`, check: `test -e "$TMPDIR/passed-before"`},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newWriterForge(t, false, pullsForPushedBranch)
			deliver := `{ printf '\nfunc delivered() {}\n' >> main.go
      git -c user.name=t -c user.email=t@example.com commit -qam deliver
      git push -q origin HEAD:refs/heads/` + writerBranch + `
      ` + tc.leaves + `; } >/dev/null 2>&1`
			report := runWithSandboxOn(t, forge, writerClaim(), acpAgentDuringPrompt(t, deliver), Config{VerifyCommands: []string{tc.check}})

			v := report.Verification
			if v == nil || v.Result != harness.VerificationFailed {
				t.Fatalf("verification = %+v, want failed: only what the agent left makes this check pass (outcome %s: %s)",
					v, report.Outcome, report.StuckReason)
			}
		})
	}
}

func TestTheOpenSpecGateRunsInAHomeTheAgentNeverHad(t *testing.T) {
	refusesTheAgentsHome := strings.Replace(fakeOpenSpecScript, "#!/bin/sh\n",
		"#!/bin/sh\n[ \"$1\" = validate ] && [ -e \"$HOME/openspec-env\" ] && exit 3\n", 1)
	fakeOpenSpec(t, refusesTheAgentsHome)
	report := runOpenSpecWorkItem(t, "openspec: add-widget", ClaimResponse{Role: "builder", Writes: true}, "fine", &openSpecAdapter{})
	if report.Outcome != work.OutcomePRUpdated {
		t.Fatalf("report = %+v, want the gate to pass in a home of its own", report)
	}
}

func TestACheckHomeIsRemovedWithTheReadOnlyDirectoriesAToolLeaves(t *testing.T) {
	parent := t.TempDir()
	home, err := newCheckHome(parent)
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(home.home(), "go", "pkg", "mod", "example.com")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "go.mod"), nil, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(module, 0o555); err != nil {
		t.Fatal(err)
	}
	home.remove()
	if left, _ := os.ReadDir(parent); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestChecksDoNotRunWithoutAHomeOfTheirOwn(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone", "checkout")
	v := runVerification(t.Context(), localHarnessSide(), gone, os.Environ(), []string{"true"}, 0)
	if v.ran() || v.result() != harness.VerificationIncomplete {
		t.Errorf("verification = %+v, want no check run and an incomplete result", v)
	}
}
