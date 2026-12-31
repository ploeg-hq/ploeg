package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/boardview"
	"github.com/ploeg-hq/ploeg/pkg/config"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/shiftengine"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const mergeRequestQuietSince = "2026-05-04T12:00:00.000Z"

func (f *projectGitLab) serves(path string, answer any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gets == nil {
		f.gets = map[string]any{}
	}
	f.gets[path] = answer
}

func (f *projectGitLab) noteCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.notes)
}

func (f *projectGitLab) mergeRequest(sha, updatedAt string) {
	mr := map[string]any{"iid": 7, "title": "Measure page visits", "description": "Why it is needed", "author": map[string]any{"username": "noor"},
		"source_branch": "feat/visits", "target_branch": "main", "sha": sha, "source_project_id": 500, "target_project_id": 500,
		"web_url": f.url + "/acme/team/app/-/merge_requests/7", "updated_at": updatedAt}
	f.serves("/merge_requests", []any{mr})
	f.serves("/merge_requests/7", mr)
	f.serves("/repository/commits/"+sha+"/statuses", []any{map[string]any{"id": 1, "name": "review-bot", "status": "success"}})
	f.serves("/pipelines", []any{})
}

func discussion(id, author, body string, resolved bool, noteID int) map[string]any {
	return map[string]any{"id": id, "notes": []any{map[string]any{"id": noteID, "body": body, "resolvable": true, "resolved": resolved,
		"author": map[string]any{"username": author}, "position": map[string]any{"new_path": "src/timing.ts", "new_line": 148}}}}
}

func registeredReadsRig(t *testing.T, silent bool) (*targetRig, *projectGitLab, *shiftengine.PullRequestReadWatch, *shiftengine.Engine) {
	t.Helper()
	registration := &config.TargetRegistration{Enabled: true, Connections: []string{"*"}, ReadPullRequests: []config.RegisteredPullRequestReads{{
		Repository: "acme/team/app", PullRequestReads: work.PullRequestReads{Authors: []string{"noor"}, Team: "readers", QuietFor: 10 * time.Minute, Silent: silent}}}}
	rig := newTargetRig(t, registration, AttributionProven)
	gl := rig.withGitLab(t)
	log := slog.New(slog.DiscardHandler)
	forges := map[string]provider.ForgeProvider{}
	forge := runtimeOnlyGitLab(rig, gl)
	forges["gitlab-main"], forges["gitlab"] = forge, forge
	plans, err := plan.Parse(`{"readers": {"rounds": [{"roles": [{"name": "reviewer", "writes": false, "cap": 0.5}]}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	engine := &shiftengine.Engine{Store: testStore, Plans: plans, Forges: forges, DefaultForge: "gitlab-main", Log: log}
	rig.server.LeaseTTL = time.Minute
	rig.server.WorkerSecurity = &WorkerSecurity{AllowLegacy: true}
	rig.server.Forges, rig.server.Engine = forges, engine
	rig.server.ClaimForges = &ForgeDirectory{Default: "forgejo", Forges: map[string]ClaimForge{},
		Runtime: map[string]ClaimForge{"gitlab-main": {Dialect: "gitlab", URL: gl.url, PloegdURL: gl.url}}}
	return rig, gl, &shiftengine.PullRequestReadWatch{Store: testStore, Forges: forges, DefaultForge: "gitlab-main", Plans: plans, Engine: engine,
		Registered: rig.svc.PullRequestReads, Log: log}, engine
}

func claimReader(t *testing.T, rig *targetRig) (claimResponse, bool) {
	t.Helper()
	code, claimed := postClaim(t, rig.server.Handler(), `{"team":"readers","role":"reviewer","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	if code != http.StatusOK && code != http.StatusNoContent {
		t.Fatalf("claim = %d", code)
	}
	return claimed, code == http.StatusOK
}

func reviewThreadsIn(t *testing.T, briefing []harness.Finding) string {
	t.Helper()
	for _, f := range briefing {
		if f.Role == boardview.ReviewThreadsRole {
			return f.Findings
		}
	}
	return ""
}

func TestAPullRequestOnARepositoryRegisteredAtRuntimeIsReadWithTheReviewThreadsOnIt(t *testing.T) {
	ctx := context.Background()
	rig, gl, watch, engine := registeredReadsRig(t, true)
	gl.mergeRequest("sha-one", mergeRequestQuietSince)
	gl.serves("/merge_requests/7/discussions", []any{
		discussion("d1", "review-bot", "<!-- fingerprint -->\n<details><summary>Search log</summary>\n\nrg visit\n\n</details>\n\n**Clear `visit` when a request fails.**", true, 901),
		discussion("d2", "noor", "I kept this on purpose.", false, 902),
		map[string]any{"id": "d3", "notes": []any{map[string]any{"id": 903, "body": "Nice work", "resolvable": false, "author": map[string]any{"username": "sam"}}}},
	})

	watch.Reconcile(ctx)
	if _, claimed := claimReader(t, rig); claimed {
		t.Fatal("a pull request was read on a repository nobody registered")
	}
	rig.register(t, `{"connection":"gl-team","repository":"acme/team/app","key":"team-app"}`)

	watch.Reconcile(ctx)
	run, claimed := claimReader(t, rig)
	if !claimed {
		t.Fatal("the merge request on the runtime target was not read")
	}
	if run.WorkItem.Origin != work.OriginPullRequest || run.WorkItem.SourcePR != 7 || run.Branch != "feat/visits" || run.Writes {
		t.Fatalf("claim = %+v on %q, want a reader on the author's branch", run.WorkItem, run.Branch)
	}
	threads := reviewThreadsIn(t, run.Briefing)
	for _, want := range []string{"2 review thread(s)", "Thread 1, open, on src/timing.ts, line 148", "I kept this on purpose.",
		"Thread 2, resolved", "review-bot wrote:", "Clear `visit` when a request fails.", gl.url + "/acme/team/app/-/merge_requests/7#note_901"} {
		if !strings.Contains(threads, want) {
			t.Errorf("the threads in the briefing lack %q:\n%s", want, threads)
		}
	}
	for _, not := range []string{"Nice work", "Search log", "fingerprint"} {
		if strings.Contains(threads, not) {
			t.Errorf("the threads in the briefing hold %q", not)
		}
	}

	gl.serves("/merge_requests/7/discussions", []any{})
	now := time.Now()
	replay, err := testStore.BriefingReplayInputs(ctx, store.BriefingRecord{ShiftID: run.Shift, Round: run.Round, Role: run.Role, ClaimedAt: &now})
	if err != nil {
		t.Fatal(err)
	}
	if again := reviewThreadsIn(t, shiftBriefing(replay, run.Round)); again != threads {
		t.Errorf("the replayed briefing differs from the claimed one:\n%s", again)
	}

	if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(work.OutcomeNoChangeNeeded, "read", "", nil, nil, nil).
		WithVerdict("request_changes").WithFindings("| thread | verdict |")); err != nil {
		t.Fatal(err)
	}
	id := rig.rows(t, `SELECT id FROM work_items WHERE origin = 'pull_request'`)
	if err := engine.EvaluateItem(ctx, int64(id)); err != nil {
		t.Fatal(err)
	}
	if n := gl.noteCount(); n != 0 {
		t.Errorf("a silent reading posted %d notes on the merge request", n)
	}
	if n := rig.rows(t, `SELECT count(*) FROM work_items WHERE origin = 'pull_request' AND state = 'done'`); n != 1 {
		t.Error("a silent reading still asks a person for something")
	}
}

func TestAPullRequestIsReadAgainAfterANewHeadOrAThreadOfSomebodyElseOnly(t *testing.T) {
	ctx := context.Background()
	rig, gl, watch, engine := registeredReadsRig(t, false)
	rig.register(t, `{"connection":"gl-team","repository":"acme/team/app","key":"team-app"}`)
	seen := []any{discussion("d1", "review-bot", "Clear it.", false, 901)}
	gl.mergeRequest("sha-one", mergeRequestQuietSince)
	gl.serves("/merge_requests/7/discussions", seen)

	read := func(why string, want bool) {
		t.Helper()
		watch.Reconcile(ctx)
		run, claimed := claimReader(t, rig)
		if claimed != want {
			t.Fatalf("%s: read = %v, want %v", why, claimed, want)
		}
		if !claimed {
			return
		}
		if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(work.OutcomeNoChangeNeeded, "read", "", nil, nil, nil).
			WithVerdict("approve").WithFindings("Nothing to change.")); err != nil {
			t.Fatal(err)
		}
		if err := engine.EvaluateItem(ctx, int64(rig.rows(t, `SELECT id FROM work_items WHERE origin = 'pull_request'`))); err != nil {
			t.Fatal(err)
		}
	}
	read("the first time", true)
	if gl.noteCount() == 0 {
		t.Error("a reading that is not silent posted nothing")
	}
	read("nothing happened", false)

	gl.mergeRequest("sha-one", "2026-05-04T13:00:00.000Z")
	seen = append(seen, discussion("d2", "noor", "A note to self.", false, 902))
	gl.serves("/merge_requests/7/discussions", seen)
	read("the author started a thread", false)

	seen = append(seen, discussion("d3", "sam", "Why not a test?", false, 903))
	gl.serves("/merge_requests/7/discussions", seen)
	read("somebody else started a thread", true)

	gl.mergeRequest("sha-two", "2026-05-04T14:00:00.000Z")
	read("a new head", true)
	gl.mergeRequest("sha-three", "2026-05-04T15:00:00.000Z")
	read("a new head past maxReviewsPerPullRequest", false)
}
