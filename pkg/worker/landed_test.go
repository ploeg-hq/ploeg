package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	earlierLog = "# Changelog\n\n- An order has a number.\n"
	landedLog  = "# Changelog\n\n- An order has a date.\n- An order has a number.\n"
	laterLog   = "# Changelog\n\n- An order has a buyer.\n- An order has a date.\n- An order has a number.\n"
)

func TestLandedOnTellsASquashedBranchFromOneWithWorkLeft(t *testing.T) {
	commit := func(t *testing.T, dir string, files map[string]string) {
		t.Helper()
		writeTree(t, dir, files)
		baseGit(t, dir, "add", "-A")
		baseGit(t, dir, "commit", "-qm", "change")
	}
	for name, c := range map[string]struct {
		afterFork func(t *testing.T, dir string)
		want      bool
	}{
		"squashed": {func(t *testing.T, dir string) {
			commit(t, dir, map[string]string{"CHANGELOG.md": landedLog, "date.js": "date\n"})
		}, true},
		"squashed, and the same lines changed again since": {func(t *testing.T, dir string) {
			commit(t, dir, map[string]string{"CHANGELOG.md": landedLog, "date.js": "date\n"})
			commit(t, dir, map[string]string{"CHANGELOG.md": laterLog, "date.js": "date and time\n"})
		}, true},
		"never merged": {func(t *testing.T, dir string) {
			commit(t, dir, map[string]string{"CHANGELOG.md": strings.Replace(earlierLog, "- ", "- An order has a buyer.\n- ", 1)})
		}, false},
		"half of it merged": {func(t *testing.T, dir string) {
			commit(t, dir, map[string]string{"CHANGELOG.md": landedLog})
		}, false},
		"pushed to after the merge": {func(t *testing.T, dir string) {
			commit(t, dir, map[string]string{"CHANGELOG.md": landedLog, "date.js": "date\n"})
			baseGit(t, dir, "checkout", "-q", writerBranch)
			commit(t, dir, map[string]string{"date.js": "date, for real\n"})
			baseGit(t, dir, "checkout", "-q", "development")
		}, false},
		"everything on it undone by a person": {func(t *testing.T, dir string) {
			baseGit(t, dir, "checkout", "-q", writerBranch)
			baseGit(t, dir, "revert", "--no-edit", "HEAD~1..HEAD", "HEAD~2..HEAD~1")
			baseGit(t, dir, "checkout", "-q", "development")
			commit(t, dir, map[string]string{"CHANGELOG.md": landedLog})
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			baseGit(t, dir, "init", "-q", "-b", "development")
			commit(t, dir, map[string]string{"CHANGELOG.md": earlierLog})
			baseGit(t, dir, "checkout", "-q", "-b", writerBranch)
			commit(t, dir, map[string]string{"date.js": "date\n"})
			commit(t, dir, map[string]string{"CHANGELOG.md": landedLog})
			baseGit(t, dir, "checkout", "-q", "development")
			c.afterFork(t, dir)

			if got := landedOn(cloneReader(context.Background(), dir), "development", writerBranch); got != c.want {
				t.Fatalf("landed = %v, want %v", got, c.want)
			}
		})
	}
}

func TestWorkHandedOverAgainAfterASquashStartsOnTheBase(t *testing.T) {
	forge := newWriterForge(t, true, pullsNone)
	forge.advanceBase(t, map[string]string{"README.md": "earlier work\n"})
	forge.advanceBase(t, map[string]string{"README.md": "earlier work, reworded since\n"})
	agent := &rebasingAgent{t: t,
		before: func() { forge.listing.Store(int32(pullsForPushedBranch)) },
		script: agentDelivers + "git push -q --force origin HEAD:refs/heads/\"$BRANCH\"\n"}

	report := runWithSandboxOn(t, forge, writerClaim(), agent, Config{ForgeTokenIsolation: ForgeTokenIsolationProxy})

	if strings.Contains(agent.prompt, "holds the earlier work") {
		t.Errorf("the writer was sent to a branch that was merged already:\n%s", agent.prompt)
	}
	if !strings.Contains(agent.prompt, `with "git checkout -B `+writerBranch+`"`) {
		t.Errorf("the writer was not told to leave the merged branch behind:\n%s", agent.prompt)
	}
	if report.Outcome != work.OutcomePROpened && report.Outcome != work.OutcomePRUpdated {
		t.Fatalf("outcome = %q (%s); agent output:\n%s", report.Outcome, report.StuckReason, agent.output)
	}
	if got := forge.branchFile(t, "README.md"); got != "earlier work, reworded since" {
		t.Errorf("README.md on the branch = %q, want the base's", got)
	}
}
