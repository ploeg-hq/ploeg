package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

var (
	dana       = commitIdentity{name: "Dana", email: "dana@example.com"}
	currentRun = commitIdentity{name: "ploeg-run-12", email: "run-12@ploeg.example"}
	earlierRun = commitIdentity{name: "ploeg-run-7", email: "run-7@ploeg.example"}
)

const earlierRunsTrailer = "\n\nAgent-Trace-Id: ploeg-000000000007\nPloeg-Run: 7"

type sharedBranchRig struct {
	*hooksRig
	person    string
	overwrite *overwriteFence
}

func newSharedBranchRig(t *testing.T) *sharedBranchRig {
	t.Helper()
	rig := newHooksRig(t, map[string]string{"main.go": "package main\n", "README.md": "# Example\n"})
	repo := harness.RepoRef{ForgeURL: strings.TrimSuffix(rig.remote, "/webgrip/example.git"), Owner: "webgrip", Name: "example"}
	fence := &overwriteFence{dir: rig.checkout, cloneURL: rig.remote, base: "development",
		token: staticForgeToken("real-forge-token").current, identity: currentRun}
	p, err := startForgeTokenProxy(repo, staticForgeToken("real-forge-token"), forgeWriter, writerBranch, testLeakScope(newLeakWatch()), fence)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	rig.proxy = p
	person := filepath.Join(t.TempDir(), "person")
	gitIn(t, "", "clone", rig.bare, person)
	return &sharedBranchRig{hooksRig: rig, person: person, overwrite: fence}
}

func commitFile(t *testing.T, dir string, by commitIdentity, name, content, message string) string {
	t.Helper()
	writeTree(t, dir, map[string]string{name: content})
	gitIn(t, dir, "add", name)
	gitAs(t, dir, by, "commit", "-m", message)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func gitAs(t *testing.T, dir string, by commitIdentity, args ...string) {
	t.Helper()
	gitIn(t, dir, append(by.gitConfig(), args...)...)
}

func (rig *sharedBranchRig) personPushes(t *testing.T, name, content, message string) string {
	t.Helper()
	gitIn(t, rig.person, "fetch", "origin")
	gitIn(t, rig.person, "checkout", "-B", writerBranch, "origin/"+writerBranch)
	pushed := commitFile(t, rig.person, dana, name, content, message)
	gitIn(t, rig.person, "push", "origin", writerBranch)
	return pushed
}

func (rig *sharedBranchRig) baseMoves(t *testing.T, name, content string) {
	t.Helper()
	gitIn(t, rig.person, "fetch", "origin")
	gitIn(t, rig.person, "checkout", "-B", "development", "origin/development")
	commitFile(t, rig.person, dana, name, content, "move the base: "+strings.TrimSpace(content))
	gitIn(t, rig.person, "push", "origin", "development")
}

func (rig *sharedBranchRig) forcePush(t *testing.T) (string, error) {
	t.Helper()
	cmd := exec.Command("git", "push", "--force", rig.remote, "HEAD:refs/heads/"+writerBranch)
	cmd.Dir = rig.checkout
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, rig.proxy.gitEnvironment()...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (rig *sharedBranchRig) branchTip(t *testing.T) string {
	t.Helper()
	return gitIn(t, rig.bare, "rev-parse", "refs/heads/"+writerBranch)
}

func TestARunsForcedPushMayNotRemoveAPersonsCommit(t *testing.T) {
	for name, rewrite := range map[string]func(t *testing.T, rig *sharedBranchRig){
		"never fetched": func(t *testing.T, rig *sharedBranchRig) {
			gitAs(t, rig.checkout, currentRun, "commit", "--amend", "-m", "the agent's change, reworded")
		},
		"fetched and rebased onto the base only": func(t *testing.T, rig *sharedBranchRig) {
			rig.baseMoves(t, "README.md", "# Example, moved\n")
			gitIn(t, rig.checkout, "fetch", "origin")
			gitAs(t, rig.checkout, currentRun, "rebase", "origin/development")
		},
		"fetched, then started over": func(t *testing.T, rig *sharedBranchRig) {
			gitIn(t, rig.checkout, "fetch", "origin")
			gitIn(t, rig.checkout, "reset", "--hard", "origin/"+writerBranch)
			gitIn(t, rig.checkout, "reset", "--hard", "origin/development")
			commitFile(t, rig.checkout, currentRun, "main.go", "package main\n\nvar redone = true\n", "do it again")
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newSharedBranchRig(t)
			commitFile(t, rig.checkout, currentRun, "main.go", "package main\n\nvar agent = true\n", "the agent's change")
			if out, err := rig.forcePush(t); err != nil {
				t.Fatalf("the Run's first push: %v\n%s", err, out)
			}
			theirs := rig.personPushes(t, "rounding.go", "package main\n", "round up instead of down")
			rewrite(t, rig)

			out, err := rig.forcePush(t)

			if err == nil || rig.branchTip(t) != theirs {
				t.Fatalf("the forced push removed Dana's commit %s from the branch:\n%s", shortCommit(theirs), out)
			}
			for _, said := range []string{shortCommit(theirs), "round up instead of down", "Dana", "git rebase FETCH_HEAD", string(refusalDropsPersonsCommits)} {
				if !strings.Contains(out, said) {
					t.Errorf("git answered the agent with\n%s\nwant it to name %q", out, said)
				}
			}
		})
	}
}

func (rig *sharedBranchRig) personAmendsTheAgentsCommit(t *testing.T, name, content string) string {
	t.Helper()
	gitIn(t, rig.person, "fetch", "origin")
	gitIn(t, rig.person, "checkout", "-B", writerBranch, "origin/"+writerBranch)
	writeTree(t, rig.person, map[string]string{name: content})
	gitIn(t, rig.person, "add", name)
	gitAs(t, rig.person, dana, "commit", "--amend", "--no-edit")
	gitIn(t, rig.person, "push", "--force", "origin", writerBranch)
	return gitIn(t, rig.person, "rev-parse", "HEAD")
}

func TestARunsForcedPushMayNotUndoWhatAPersonAmendedInItsCommit(t *testing.T) {
	for name, fetches := range map[string]bool{"never fetched": false, "fetched, not looked at": true} {
		t.Run(name, func(t *testing.T) {
			rig := newSharedBranchRig(t)
			commitFile(t, rig.checkout, currentRun, "main.go", "package main\n\nvar agent = true\n", "the agent's change")
			if out, err := rig.forcePush(t); err != nil {
				t.Fatalf("the Run's first push: %v\n%s", err, out)
			}
			theirs := rig.personAmendsTheAgentsCommit(t, "main.go", "package main\n\nvar agent = \"corrected\"\n")
			if fetches {
				gitIn(t, rig.checkout, "fetch", "origin")
			}
			commitFile(t, rig.checkout, currentRun, "more.go", "package main\n", "the agent's second change")

			out, err := rig.forcePush(t)

			if err == nil || rig.branchTip(t) != theirs {
				t.Fatalf("the forced push removed what Dana amended in %s from the branch:\n%s", shortCommit(theirs), out)
			}
			for _, said := range []string{shortCommit(theirs), "the agent's change", "by Dana", "git rebase FETCH_HEAD", string(refusalDropsPersonsCommits)} {
				if !strings.Contains(out, said) {
					t.Errorf("git answered the agent with\n%s\nwant it to name %q", out, said)
				}
			}

			gitIn(t, rig.checkout, "fetch", rig.bare, writerBranch)
			gitAs(t, rig.checkout, currentRun, "rebase", "--onto", "FETCH_HEAD", "HEAD~1")
			if out, err := rig.forcePush(t); err != nil {
				t.Fatalf("the push the refusal asked for was refused as well: %v\n%s", err, out)
			}
			gitAs(t, rig.checkout, currentRun, "reset", "--soft", "HEAD~2")
			gitAs(t, rig.checkout, currentRun, "commit", "-m", "both changes in one commit")
			if out, err := rig.forcePush(t); err != nil {
				t.Fatalf("a rewrite of the version the Run already built on was refused: %v\n%s", err, out)
			}
		})
	}
}

func TestARunThatPutsItsWorkOnTopOfAPersonsCommitMayPush(t *testing.T) {
	rig := newSharedBranchRig(t)
	commitFile(t, rig.checkout, currentRun, "main.go", "package main\n\nvar agent = true\n", "the agent's change")
	if out, err := rig.forcePush(t); err != nil {
		t.Fatalf("the Run's first push: %v\n%s", err, out)
	}
	rig.personPushes(t, "rounding.go", "package main\n", "round up instead of down")
	commitFile(t, rig.checkout, currentRun, "more.go", "package main\n", "the agent's second change")
	if _, err := rig.forcePush(t); err == nil {
		t.Fatal("the push that removes Dana's commit was not refused")
	}

	gitIn(t, rig.checkout, "fetch", rig.bare, writerBranch)
	gitAs(t, rig.checkout, currentRun, "rebase", "FETCH_HEAD")

	if out, err := rig.forcePush(t); err != nil {
		t.Fatalf("the push the refusal asked for was refused as well: %v\n%s", err, out)
	}
}

func TestARunMayRewriteABranchThatKeepsEveryPersonsCommit(t *testing.T) {
	for name, tc := range map[string]struct {
		onBranch func(t *testing.T, rig *sharedBranchRig)
		rewrite  func(t *testing.T, rig *sharedBranchRig)
	}{
		"rebasing a person's commit along": {
			onBranch: func(t *testing.T, rig *sharedBranchRig) {
				rig.personPushes(t, "rounding.go", "package main\n", "round up instead of down")
			},
			rewrite: func(t *testing.T, rig *sharedBranchRig) {
				rig.baseMoves(t, "README.md", "# Example, moved\n")
				gitIn(t, rig.checkout, "fetch", "origin")
				gitIn(t, rig.checkout, "reset", "--hard", "origin/"+writerBranch)
				gitAs(t, rig.checkout, currentRun, "rebase", "origin/development")
			},
		},
		"undoing only the rebase a person did of the agent's commit": {
			onBranch: func(t *testing.T, rig *sharedBranchRig) {
				rig.baseMoves(t, "README.md", "# Example, moved\n")
				gitIn(t, rig.person, "checkout", "-B", writerBranch, "origin/"+writerBranch)
				gitAs(t, rig.person, dana, "rebase", "origin/development")
				gitIn(t, rig.person, "push", "--force", "origin", writerBranch)
			},
			rewrite: func(t *testing.T, rig *sharedBranchRig) {
				commitFile(t, rig.checkout, currentRun, "more.go", "package main\n", "the agent's second change")
			},
		},
		"replacing an earlier Run's commit": {
			onBranch: func(t *testing.T, rig *sharedBranchRig) {
				commitFile(t, rig.checkout, earlierRun, "old.go", "package main\n", "an earlier attempt"+earlierRunsTrailer)
			},
			rewrite: func(t *testing.T, rig *sharedBranchRig) {
				gitIn(t, rig.checkout, "reset", "--hard", "origin/development")
				commitFile(t, rig.checkout, currentRun, "main.go", "package main\n\nvar redone = true\n", "do it again")
			},
		},
		"replacing the commit of an earlier Run's GitLab token without trailers": {
			onBranch: func(t *testing.T, rig *sharedBranchRig) {
				commitFile(t, rig.checkout, commitIdentity{name: "ploeg-run-7", email: "project_3_bot_0a1b2c@noreply.gitlab.example"},
					"old.go", "package main\n", "an earlier attempt")
			},
			rewrite: func(t *testing.T, rig *sharedBranchRig) {
				gitIn(t, rig.checkout, "reset", "--hard", "origin/development")
				commitFile(t, rig.checkout, currentRun, "main.go", "package main\n\nvar redone = true\n", "do it again")
			},
		},
		"flattening the merge a person made to update the branch": {
			onBranch: func(t *testing.T, rig *sharedBranchRig) {
				rig.baseMoves(t, "README.md", "# Example, moved\n")
				gitIn(t, rig.person, "checkout", "-B", writerBranch, "origin/"+writerBranch)
				gitAs(t, rig.person, dana, "merge", "--no-ff", "-m", "update the branch", "origin/development")
				gitIn(t, rig.person, "push", "origin", writerBranch)
			},
			rewrite: func(t *testing.T, rig *sharedBranchRig) {
				gitIn(t, rig.checkout, "fetch", "origin")
				gitIn(t, rig.checkout, "reset", "--hard", "origin/"+writerBranch)
				gitAs(t, rig.checkout, currentRun, "rebase", "--force-rebase", "origin/development")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newSharedBranchRig(t)
			commitFile(t, rig.checkout, currentRun, "main.go", "package main\n\nvar agent = true\n", "the agent's change")
			if out, err := rig.forcePush(t); err != nil {
				t.Fatalf("the Run's first push: %v\n%s", err, out)
			}
			tc.onBranch(t, rig)
			if out, err := rig.forcePush(t); err != nil && rig.branchTip(t) == "" {
				t.Fatalf("setting the branch up: %v\n%s", err, out)
			}
			before := rig.branchTip(t)
			tc.rewrite(t, rig)

			if out, err := rig.forcePush(t); err != nil || rig.branchTip(t) == before {
				t.Fatalf("a rewrite that loses no person's work was refused: %v\n%s", err, out)
			}
		})
	}
}

func TestAShallowCheckoutDoesNotMistakeTheBasesHistoryForAPersonsCommits(t *testing.T) {
	rig := newSharedBranchRig(t)
	for _, content := range []string{"1", "2", "3", "4", "5", "6"} {
		rig.baseMoves(t, "README.md", content+"\n")
	}
	gitIn(t, rig.person, "checkout", "-B", writerBranch, "development~3")
	commitFile(t, rig.person, earlierRun, "old.go", "package main\n", "an earlier attempt"+earlierRunsTrailer)
	gitIn(t, rig.person, "push", "origin", writerBranch)
	rig.overwrite.start = rig.branchTip(t)
	if err := os.RemoveAll(rig.checkout); err != nil {
		t.Fatal(err)
	}
	gitIn(t, "", "clone", "--depth", "2", "--branch", "development", "file://"+rig.bare, rig.checkout)
	gitIn(t, rig.checkout, "fetch", "--depth", "3", "origin", writerBranch)
	commitFile(t, rig.checkout, currentRun, "main.go", "package main\n\nvar redone = true\n", "do it again")

	if out, err := rig.forcePush(t); err != nil {
		t.Fatalf("the base's own commits were taken for a person's work on the branch: %v\n%s", err, out)
	}
}

func TestAWriterCannotPushOverWhatAPersonPushedDuringItsRun(t *testing.T) {
	forge := newWriterForge(t, false, pullsForPushedBranch)
	person := filepath.Join(t.TempDir(), "person")
	const asDana = `git -c user.name=Dana -c user.email=dana@example.com `
	duringRun := `printf '// x\n' >> main.go; ` + commitAndPush + `
git clone -q -b ` + writerBranch + ` ` + forge.bare + ` ` + person + ` >/dev/null 2>&1
(cd ` + person + ` && printf 'package main\n' > rounding.go && git add rounding.go && ` + asDana + `commit -qm "round up" && git push -q origin ` + writerBranch + `) >/dev/null 2>&1
git -c user.name=t -c user.email=t@example.com commit -q --amend -m reworded >/dev/null 2>&1
git push -q --force origin HEAD:refs/heads/` + writerBranch + ` >/dev/null 2>&1`

	runOpenHandsWriter(t, forge, openHandsAgent(t, duringRun))

	if got := forge.branchFile(t, "rounding.go"); got != "package main" {
		t.Fatalf("the branch's rounding.go = %q, want what the person pushed while the agent worked", got)
	}
}

func TestAPersonsPushDuringARunLeavesItsPullRequestOpenedForReview(t *testing.T) {
	forge := newWriterForge(t, false, pullsForPushedBranch)
	person := filepath.Join(t.TempDir(), "person")
	duringRun := `printf '// x\n' >> main.go; ` + commitAndPush + `
git clone -q -b ` + writerBranch + ` ` + forge.bare + ` ` + person + ` >/dev/null 2>&1
(cd ` + person + ` && printf 'package main\n' > rounding.go && git add rounding.go && git -c user.name=Dana -c user.email=dana@example.com commit -qm "round up" && git push -q origin ` + writerBranch + `) >/dev/null 2>&1`

	report := runOpenHandsWriter(t, forge, openHandsAgent(t, duringRun))

	if got := forge.branchFile(t, "rounding.go"); got != "package main" {
		t.Fatalf("the branch's rounding.go = %q, want what the person pushed while the agent worked", got)
	}
	if report.Outcome != work.OutcomePROpened {
		t.Fatalf("outcome = %q: %s; want the pull request the Run opened", report.Outcome, report.StuckReason)
	}
}
