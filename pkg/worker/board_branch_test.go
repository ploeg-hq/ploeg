package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// git runs one git command in the forge's own repository.
func (f *reviewForge) git(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runGit(context.Background(), f.bare, "", "", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// squashMerge puts the change of the branch under review on the base branch as
// one new commit and keeps the branch, as a forge does unless it is told not to.
func (f *reviewForge) squashMerge(t *testing.T) {
	t.Helper()
	merged := f.git(t, "commit-tree", reviewBranch+"^{tree}", "-p", "development", "-m", "squashed")
	f.git(t, "update-ref", "refs/heads/development", merged)
}

type boardRecorder struct {
	mu    sync.Mutex
	asked []work.BoardChangesRequest
}

func (b *boardRecorder) server(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req work.BoardChangesRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil && req.Checkpoint != "" {
			b.mu.Lock()
			b.asked = append(b.asked, req)
			b.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(work.BoardChangesResponse{})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// A task that is handed over again starts on the base branch when the branch of
// its earlier attempt holds nothing new. Nobody moved that branch, so the reader
// is not sent back to read it.
func TestABranchKeptFromAnEarlierAttemptIsNoNewsToTheReaderOnTheBase(t *testing.T) {
	forge := newReviewForge(t, true)
	forge.squashMerge(t)
	var board boardRecorder
	adapter := &openSpecAdapter{report: harness.OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Summary: "ok", Findings: "clear"}}
	w := New(Config{APIURL: board.server(t), ForgeURL: forge.url, DefaultForge: harness.ForgeForgejo, BuilderToken: "tok",
		ForgeTokenAccess: ForgeTokenReadOnly, RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development",
		WorkDir: t.TempDir()}, adapter, llmbroker.Static{}, discardLog())
	report := w.execute(context.Background(), &ClaimResponse{RunToken: "rt", Role: "tests", Round: 1, PreAuthor: true, Board: &work.BoardVersions{},
		WorkItem: work.WorkItem{ID: "1", ExternalID: "9", Title: "t"}}, reviewBranch, "trace", "", "")
	if !adapter.ran || !strings.Contains(adapter.prompt, "on the base branch development") {
		t.Fatalf("ran=%v report=%+v, want the reader to run on the base", adapter.ran, report)
	}
	board.mu.Lock()
	defer board.mu.Unlock()
	if len(board.asked) == 0 {
		t.Fatal("the worker did not ask what changed on the board")
	}
	for _, asked := range board.asked {
		if asked.ForgeHead != forge.commit || asked.ForgeMovedByOthers {
			t.Errorf("asked %+v, want head %s that nobody moved", asked, forge.commit)
		}
	}
}

func TestAPushToTheKeptBranchIsStillNewsToTheReaderOnTheBase(t *testing.T) {
	forge := newReviewForge(t, true)
	forge.squashMerge(t)
	cloneDir, cloneURL := forge.clone(t)
	ctx := context.Background()
	if commit, report, failed := checkoutBranchUnderReview(ctx, discardLog(), cloneDir, cloneURL, "tok", reviewBranch, "development", true); failed || commit != "" {
		t.Fatalf("failed=%v commit=%q report=%+v, want the reader on the base", failed, commit, report)
	}
	read := remoteForgeHead(cloneDir, cloneURL, func(context.Context) string { return "tok" }, reviewBranch,
		briefedBranchHead(ctx, cloneDir, reviewBranch, headCommit(ctx, cloneDir), false), false)
	if head, byOthers := read(ctx); head != forge.commit || byOthers {
		t.Fatalf("before the push: head %q, byOthers %v", head, byOthers)
	}
	pushed := forge.git(t, "commit-tree", reviewBranch+"^{tree}", "-p", reviewBranch, "-m", "more work")
	forge.git(t, "update-ref", "refs/heads/"+reviewBranch, pushed)
	if head, byOthers := read(ctx); head != pushed || !byOthers {
		t.Fatalf("after the push: head %q, byOthers %v, want %s by others", head, byOthers, pushed)
	}
}
