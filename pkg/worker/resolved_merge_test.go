package worker

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	agentsMain   = "package main\n\nvar limit = 6\n"
	basesMain    = "package main\n\nvar limit = 5 * rate\n"
	resolvedMain = "package main\n\nvar limit = 6 * rate\n"
)

func (rig *sharedBranchRig) agentPushes(t *testing.T) {
	t.Helper()
	commitFile(t, rig.checkout, currentRun, "main.go", agentsMain, "raise the limit")
	if out, err := rig.forcePush(t); err != nil {
		t.Fatalf("the Run's first push: %v\n%s", err, out)
	}
}

func (rig *sharedBranchRig) mergesTheBase(t *testing.T, by commitIdentity, resolved string) string {
	t.Helper()
	gitIn(t, rig.person, "fetch", "origin")
	gitIn(t, rig.person, "checkout", "-B", writerBranch, "origin/"+writerBranch)
	if resolved == "" {
		gitAs(t, rig.person, by, "merge", "--no-edit", "origin/development")
	} else {
		gitAs(t, rig.person, by, "merge", "--no-commit", "-s", "ours", "origin/development")
		commitFile(t, rig.person, by, "main.go", resolved, "Merge branch 'development' into "+writerBranch)
	}
	gitIn(t, rig.person, "push", "origin", writerBranch)
	return gitIn(t, rig.person, "rev-parse", "HEAD")
}

func (rig *sharedBranchRig) agentRebases(t *testing.T, resolved string) {
	t.Helper()
	gitIn(t, rig.checkout, "fetch", "origin")
	gitIn(t, rig.checkout, "reset", "--hard", "origin/development")
	commitFile(t, rig.checkout, currentRun, "main.go", resolved, "raise the limit")
	commitFile(t, rig.checkout, currentRun, "CHANGELOG.md", "limit raised\n", "say so in the changelog")
}

func TestARebaseMayNotThrowAwayTheConflictAPersonResolvedInAMerge(t *testing.T) {
	rig := newSharedBranchRig(t)
	rig.agentPushes(t)
	rig.baseMoves(t, "main.go", basesMain)
	theirs := rig.mergesTheBase(t, dana, resolvedMain)
	rig.agentRebases(t, agentsMain)

	out, err := rig.forcePush(t)

	if err == nil || rig.branchTip(t) != theirs {
		t.Fatalf("the forced push threw away the conflict Dana resolved in %s:\n%s", shortCommit(theirs), out)
	}
	for _, said := range []string{shortCommit(theirs), "Dana", "conflicts they resolved", "git cherry-pick", string(refusalDropsPersonsCommits)} {
		if !strings.Contains(out, said) {
			t.Errorf("git answered the agent with\n%s\nwant it to name %q", out, said)
		}
	}

	gitIn(t, rig.checkout, "fetch", "origin", writerBranch)
	own := gitIn(t, rig.checkout, "rev-parse", "HEAD")
	gitIn(t, rig.checkout, "checkout", "-B", writerBranch, "FETCH_HEAD")
	gitAs(t, rig.checkout, currentRun, "cherry-pick", own)
	if out, err := rig.forcePush(t); err != nil {
		t.Fatalf("the push the refusal asks for: %v\n%s", err, out)
	}
	if got := gitIn(t, rig.bare, "show", "refs/heads/"+writerBranch+":main.go"); got+"\n" != resolvedMain {
		t.Errorf("main.go on the branch is\n%s\nwant what Dana resolved", got)
	}
}

func TestARebaseMayLeaveOutAMergeThatLosesNothing(t *testing.T) {
	for name, merge := range map[string]func(t *testing.T, rig *sharedBranchRig){
		"git merged it by itself": func(t *testing.T, rig *sharedBranchRig) {
			rig.baseMoves(t, "README.md", "# Example, moved\n")
			rig.mergesTheBase(t, dana, "")
			rig.agentRebases(t, agentsMain)
		},
		"a person resolved a conflict and the rebase resolved it the same way": func(t *testing.T, rig *sharedBranchRig) {
			rig.baseMoves(t, "main.go", basesMain)
			rig.mergesTheBase(t, dana, resolvedMain)
			rig.agentRebases(t, resolvedMain)
		},
		"an earlier Run resolved the conflict": func(t *testing.T, rig *sharedBranchRig) {
			rig.baseMoves(t, "main.go", basesMain)
			rig.mergesTheBase(t, currentRun, resolvedMain)
			rig.agentRebases(t, agentsMain)
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newSharedBranchRig(t)
			rig.agentPushes(t)
			merge(t, rig)

			if out, err := rig.forcePush(t); err != nil {
				t.Fatalf("the push was refused: %v\n%s", err, out)
			}
		})
	}
}

func (f *writerForge) personResolvesAConflict(t *testing.T) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "person")
	baseGit(t, "", "clone", "-q", f.bare, dir)
	baseGit(t, dir, "checkout", "-q", "-b", writerBranch, "origin/"+writerBranch)
	writeTree(t, dir, map[string]string{"main.go": agentsMain})
	baseGit(t, dir, "commit", "-qam", "raise the limit")
	baseGit(t, dir, "push", "-q", "origin", writerBranch)
	f.advanceBase(t, map[string]string{"main.go": basesMain})
	baseGit(t, dir, "fetch", "-q", "origin")
	baseGit(t, dir, "merge", "-q", "--no-commit", "-s", "ours", "origin/development")
	writeTree(t, dir, map[string]string{"main.go": resolvedMain})
	baseGit(t, dir, "commit", "-qam", "Merge branch 'development' into "+writerBranch)
	baseGit(t, dir, "push", "-q", "origin", writerBranch)
}

const agentCorrects = "git checkout -q -B \"$BRANCH\" \"origin/$BRANCH\"\necho corrected > notes.txt\ngit add notes.txt\ngit commit -qm correction\n"

func TestABranchWithAConflictResolvedInAMergeTakesItsBaseInWithAMerge(t *testing.T) {
	forge := newWriterForge(t, true, pullsForPushedBranch)
	forge.personResolvesAConflict(t)
	agent := &rebasingAgent{t: t, script: agentCorrects + agentPushes,
		after: func() { forge.advanceBase(t, map[string]string{"CHANGELOG.md": "base\n"}) }}

	report := runWithSandboxOn(t, forge, writerClaim(), agent, Config{})

	if report.Outcome != work.OutcomePRUpdated {
		t.Fatalf("outcome = %q (%s), want pr_updated", report.Outcome, report.StuckReason)
	}
	if !forge.branchContainsBase(t) {
		t.Error("the branch does not contain its base")
	}
	if got := forge.branchFile(t, "main.go"); got+"\n" != resolvedMain {
		t.Errorf("main.go on the branch is\n%s\nwant what the person resolved", got)
	}
	if !strings.Contains(report.Summary, "[merged development into it]") || !strings.Contains(report.Findings, "It did not rebase") {
		t.Errorf("summary %q, findings:\n%s", report.Summary, report.Findings)
	}
	if !strings.Contains(agent.prompt, "never rebase this branch") {
		t.Errorf("the writer was not told that a rebase throws the resolved merge away:\n%s", agent.prompt)
	}
}

func TestANewConflictOnABranchThatMergesItsBaseReachesAPerson(t *testing.T) {
	forge := newWriterForge(t, true, pullsForPushedBranch)
	forge.personResolvesAConflict(t)
	var delivered string
	agent := &rebasingAgent{t: t, script: agentCorrects + agentPushes, after: func() {
		delivered = forge.branchHead()
		forge.advanceBase(t, map[string]string{"main.go": "package main\n\nvar limit = 5 * rate * 2\n"})
	}}

	report := runWithSandboxOn(t, forge, writerClaim(), agent, Config{})

	if report.Outcome != work.OutcomeStuck || !strings.Contains(report.StuckReason, "main.go") {
		t.Fatalf("outcome = %q (%s), want stuck naming main.go", report.Outcome, report.StuckReason)
	}
	if forge.branchHead() != delivered {
		t.Error("the worker pushed a merge it could not finish")
	}
}

func TestAWriterOnABranchWithoutAResolvedMergeMayBringItUpToDateAsItsRepositoryDoes(t *testing.T) {
	forge := newWriterForge(t, true, pullsForPushedBranch)
	agent := &rebasingAgent{t: t, script: agentCorrects + agentPushes}

	runWithSandboxOn(t, forge, writerClaim(), agent, Config{})

	for _, choice := range []string{"rebase", "force-with-lease"} {
		if strings.Contains(agent.prompt, choice) {
			t.Errorf("the writer was told about %q, which its repository decides:\n%s", choice, agent.prompt)
		}
	}
}
