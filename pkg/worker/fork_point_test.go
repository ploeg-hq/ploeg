package worker

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func gitAsTheAgent(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=agent", "-c", "user.email=agent@example.com"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestABranchTheBaseLeftFarBehindKeepsItsForkPoint(t *testing.T) {
	previous := moreHistory
	moreHistory = []string{"--deepen=20", "--unshallow"}
	t.Cleanup(func() { moreHistory = previous })
	for name, ahead := range map[string]int{"within the clone": 10, "after one more fetch": 60, "at the start of the history": 90} {
		t.Run(name, func(t *testing.T) {
			forge := newReviewForgeAhead(t, true, ahead)
			t.Run("the reviewer sees the change alone", func(t *testing.T) {
				reviewer := &openSpecAdapter{report: harness.OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Verdict: harness.VerdictApprove}}
				reviewer.edit = func(dir string) {
					if changed := gitAsTheAgent(t, dir, "diff", "--name-only", "development..."+reviewBranch); changed != "main.go" {
						t.Errorf("the change under review touches %q, want main.go", changed)
					}
				}
				if report, _ := runReader(t, forge, ClaimResponse{Role: "reviewer", Round: 3}, reviewer); !reviewer.ran {
					t.Fatalf("the reviewer never ran: %+v", report)
				}
			})
			t.Run("the writer rebases its own commit alone", func(t *testing.T) {
				writer := &openSpecAdapter{report: harness.OutcomeReport{Outcome: work.OutcomeNoChangeNeeded}}
				writer.edit = func(dir string) {
					gitAsTheAgent(t, dir, "switch", "--quiet", "--create", reviewBranch, "origin/"+reviewBranch)
					gitAsTheAgent(t, dir, "rebase", "--quiet", "origin/development")
					if commits := gitAsTheAgent(t, dir, "log", "--format=%s", "origin/development..HEAD"); commits != "work" {
						t.Errorf("the rebased branch holds %q, want the writer's commit alone", commits)
					}
				}
				if report, _ := runReader(t, forge, ClaimResponse{Role: "builder", Round: 4, Writes: true}, writer); !writer.ran {
					t.Fatalf("the writer never ran: %+v", report)
				}
			})
		})
	}
}

func TestAPushIsCheckedAgainstTheForkPointAShallowCloneHides(t *testing.T) {
	ctx := context.Background()
	forge := newReviewForgeAhead(t, true, 60)
	cloneDir, cloneURL := forge.clone(t)
	if out, err := runGit(ctx, cloneDir, cloneURL, "tok", fetchBranchArgs(reviewBranch)...); err != nil {
		t.Fatalf("fetch: %v\n%s", err, out)
	}
	repo, err := openWorkerRepository(ctx, cloneDir, cloneURL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer repo.remove()
	changes, err := changesSinceFork(ctx, repo, "development", "", repositoryHooksBaseRef, forge.commit)
	if err != nil || len(changes) != 1 || changes[0].Path != "main.go" {
		t.Errorf("changes = %+v, err = %v; want main.go alone", changes, err)
	}
}

func TestAForgeThatDoesNotGiveTheHistoryFailsTheRunAsInfrastructure(t *testing.T) {
	report := historyMissingReport("agent/vik-9", []byte("remote: busy\nfatal: the remote end hung up unexpectedly\n"))
	if report.Outcome != work.OutcomeFailed || report.FailureReason != string(work.FailureInfraNode) || !strings.Contains(report.Summary, "agent/vik-9") || !strings.Contains(report.Summary, "hung up") {
		t.Errorf("report = %+v, want an infrastructure failure naming the branch and git's reason", report)
	}
	if silent := historyMissingReport("agent/vik-9", nil); !strings.Contains(silent.Summary, "no answer from the forge within 5m") {
		t.Errorf("summary = %q, want it to say the forge did not answer", silent.Summary)
	}
}
