package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	catalogFile = "catalog.md"
	catalog     = "# Catalog\n\n- apples\n- bread\n- cheese\n- dates\n- eggs\n- figs\n"
)

// teamForge is one repository on a real git server in which every pushed
// branch below agent/ or people/ has an open pull request, numbered in the
// order they were opened.
type teamForge struct {
	*writerForge
	url string

	mu     sync.Mutex
	opened []string
	drafts map[string]bool
	asked  int
}

func newTeamForge(t *testing.T) *teamForge {
	t.Helper()
	inner := newWriterForge(t, false, pullsNone)
	inner.advanceBase(t, map[string]string{catalogFile: catalog})
	f := &teamForge{writerForge: inner, drafts: map[string]bool{}}
	git, err := url.Parse(inner.url)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", httputil.NewSingleHostReverseProxy(git))
	mux.HandleFunc("/api/v1/repos/webgrip/example/pulls", func(w http.ResponseWriter, _ *http.Request) {
		type repo struct {
			FullName string `json:"full_name"`
		}
		type side struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo repo   `json:"repo"`
		}
		type pull struct {
			Number int    `json:"number"`
			URL    string `json:"html_url"`
			Head   side   `json:"head"`
			Base   side   `json:"base"`
		}
		pulls := []pull{}
		for _, pr := range f.open(t) {
			example := repo{"webgrip/example"}
			pulls = append(pulls, pull{pr.Number, pr.URL, side{pr.Branch, f.headOf(t, pr.Branch), example}, side{pr.Base, "", example}})
		}
		_ = json.NewEncoder(w).Encode(pulls)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *teamForge) headOf(t *testing.T, branch string) string {
	return baseGit(t, "", "--git-dir", f.bare, "rev-parse", "refs/heads/"+branch)
}

func (f *teamForge) open(t *testing.T) []work.OpenPullRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	branches := strings.Fields(baseGit(t, "", "--git-dir", f.bare, "for-each-ref", "--format=%(refname:short)", "refs/heads/agent", "refs/heads/people"))
	for _, b := range branches {
		if !slices.Contains(f.opened, b) {
			f.opened = append(f.opened, b)
		}
	}
	var out []work.OpenPullRequest
	for i, b := range f.opened {
		if slices.Contains(branches, b) {
			out = append(out, work.OpenPullRequest{Number: i + 1, URL: fmt.Sprintf("%s/webgrip/example/pulls/%d", f.url, i+1), Title: "Change of " + b,
				Branch: b, Base: "development", Draft: f.drafts[b]})
		}
	}
	return out
}

func (f *teamForge) push(t *testing.T, branch, script string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "person")
	baseGit(t, "", "clone", "-q", "--branch", "development", f.bare, dir)
	baseGit(t, dir, "checkout", "-q", "-b", branch)
	cmd := exec.Command("sh", "-ec", script)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	baseGit(t, dir, "add", ".")
	baseGit(t, dir, "commit", "-qm", "a person's change")
	baseGit(t, dir, "push", "-q", "--force", "origin", branch)
	f.open(t)
}

func (f *teamForge) runAPI(t *testing.T, own string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/open-pull-requests") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		f.mu.Lock()
		f.asked++
		f.mu.Unlock()
		beside := slices.DeleteFunc(f.open(t), func(pr work.OpenPullRequest) bool { return pr.Branch == own })
		_ = json.NewEncoder(w).Encode(work.OpenPullRequestsResponse{PullRequests: beside})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

type turnAgent struct {
	t       *testing.T
	scripts []string
	between func(turn int)
	prompts []string
	env     []string
}

func (a *turnAgent) Name() string     { return "turns" }
func (a *turnAgent) ExpectsLLM() bool { return false }
func (a *turnAgent) Run(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	prompt := env.Prompt
	for turn, script := range a.scripts {
		a.prompts = append(a.prompts, prompt)
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir, cmd.Env = env.RepoDir, append(append([]string{}, env.BaseEnv...), "BRANCH="+spec.Branch)
		if out, err := cmd.CombinedOutput(); err != nil {
			a.t.Errorf("turn %d: %v\n%s", turn, err, out)
		}
		if a.between != nil {
			a.between(turn)
		}
		if turn > 0 {
			break
		}
		if prompt = env.CatchUp(ctx); prompt == "" {
			break
		}
	}
	return harness.OutcomeReport{}, nil
}

const (
	startsBranch = "git checkout -q -b \"$BRANCH\"\n"
	commitsAll   = "git add -A\ngit commit -qm work\n"
	pushesWork   = "git push -q --force origin HEAD:refs/heads/\"$BRANCH\"\n"
)

func addsAtTheEnd(item string) string { return "echo '- " + item + "' >> " + catalogFile + "\n" }

func movesItsLine(item, after string) string {
	return "sed -i '/^- " + item + "$/d' " + catalogFile + "\nsed -i 's/^- " + after + "$/&\\n- " + item + "/' " + catalogFile + "\n"
}

func runBeside(t *testing.T, f *teamForge, id string, fitted bool, agent harness.Adapter) harness.OutcomeReport {
	t.Helper()
	branch := "agent/vik-" + id
	w := New(Config{APIURL: f.runAPI(t, branch), ForgeURL: f.url, DefaultForge: harness.ForgeForgejo, BuilderToken: "tok",
		RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development", WorkDir: t.TempDir()}, agent, llmbroker.Static{}, discardLog())
	claimed := &ClaimResponse{RunToken: "rt-" + id, Role: "builder", Writes: true, OpenPullRequests: fitted, WorkItem: work.WorkItem{ID: id, ExternalID: id, Title: "t"}}
	return w.execute(context.Background(), claimed, branch, "trace", "", "")
}

func (f *teamForge) mergesInOrder(t *testing.T, branches []string) error {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "forge")
	baseGit(t, "", "clone", "-q", "--branch", "development", f.bare, dir)
	for _, b := range branches {
		cmd := exec.Command("git", "-c", "user.name=forge", "-c", "user.email=forge@example.com", "merge", "-q", "--no-ff", "--no-edit", "origin/"+b)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("merging %s in the order %v: %s", b, branches, out)
		}
	}
	merged, err := os.ReadFile(filepath.Join(dir, catalogFile))
	if err != nil {
		return err
	}
	for _, item := range []string{"grapes", "honey", "ice"} {
		if strings.Count(string(merged), "- "+item+"\n") != 1 {
			return fmt.Errorf("%s is not in the merged catalog once:\n%s", item, merged)
		}
	}
	return nil
}

func ordersOf(branches []string) [][]string {
	if len(branches) < 2 {
		return [][]string{branches}
	}
	var out [][]string
	for i, first := range branches {
		for _, rest := range ordersOf(slices.Concat(branches[:i:i], branches[i+1:])) {
			out = append(out, append([]string{first}, rest...))
		}
	}
	return out
}

// ADR-0226: three agents start from the same commit, change the same file in
// the same place, and finish one after another. Fitted, their pull requests
// merge in every order without a person resolving anything. The same three
// agents without it conflict, which is what shows that this test can fail.
func TestThreeAgentsThatChangeOneFileDeliverPullRequestsThatMergeInEveryOrder(t *testing.T) {
	items := []string{"grapes", "honey", "ice"}
	freeSpots := []string{"apples", "cheese", "eggs"}
	for _, fitted := range []bool{true, false} {
		t.Run(fmt.Sprintf("fitted=%v", fitted), func(t *testing.T) {
			forge := newTeamForge(t)
			var edited, all sync.WaitGroup
			edited.Add(len(items))
			finished := make([]chan struct{}, len(items)+1)
			for i := range finished {
				finished[i] = make(chan struct{})
			}
			close(finished[0])
			reports := make([]harness.OutcomeReport, len(items))
			branches := make([]string, len(items))
			for i, item := range items {
				branches[i] = fmt.Sprintf("agent/vik-%d", 40+i)
				agent := &turnAgent{t: t, scripts: []string{
					startsBranch + addsAtTheEnd(item) + commitsAll,
					movesItsLine(item, freeSpots[i]) + commitsAll,
				}, between: func(turn int) {
					if turn == 0 {
						edited.Done()
						edited.Wait()
						<-finished[i]
					}
				}}
				agent.scripts[1] += pushesWork
				pushing := &pushesAfterItsTurn{turnAgent: agent}
				all.Go(func() {
					defer close(finished[i+1])
					reports[i] = runBeside(t, forge, fmt.Sprint(40+i), fitted, pushing)
				})
			}
			all.Wait()
			for i, r := range reports {
				if r.Outcome != work.OutcomePROpened {
					t.Fatalf("agent %d ended %s (%s)", i, r.Outcome, r.StuckReason)
				}
				if fitted && (r.Delivery.Fit == nil || len(r.Delivery.Fit.Conflicting()) != 0 || len(r.Delivery.Fit.Beside) != i) {
					t.Errorf("agent %d delivered with fit %+v, want %d pull requests beside it and no conflict", i, r.Delivery.Fit, i)
				}
				if fitted && r.Delivery.Fit != nil && (len(r.Delivery.Fit.Asked) > 0) != (i > 0) {
					t.Errorf("agent %d was asked to fit beside %v, want that of every agent but the first", i, r.Delivery.Fit.Asked)
				}
			}
			var failed error
			for _, order := range ordersOf(branches) {
				if err := forge.mergesInOrder(t, order); err != nil {
					failed = err
				}
			}
			if fitted && failed != nil {
				t.Error(failed)
			}
			if !fitted && failed == nil {
				t.Error("the three changes merge without being fitted, so this test proves nothing")
			}
		})
	}
}

// pushesAfterItsTurn delivers the first turn's work before it catches up, as an
// agent does that pushes at the end of its turn.
type pushesAfterItsTurn struct{ *turnAgent }

func (a *pushesAfterItsTurn) Run(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	catchUp := env.CatchUp
	env.CatchUp = func(ctx context.Context) string {
		cmd := exec.Command("sh", "-ec", pushesWork)
		cmd.Dir, cmd.Env = env.RepoDir, append(append([]string{}, env.BaseEnv...), "BRANCH="+spec.Branch)
		if out, err := cmd.CombinedOutput(); err != nil {
			a.t.Errorf("push: %v\n%s", err, out)
		}
		return catchUp(ctx)
	}
	return a.turnAgent.Run(ctx, spec, env)
}

func TestAWritingRunIsToldWhichPullRequestsAreOpen(t *testing.T) {
	forge := newTeamForge(t)
	forge.push(t, "people/ada", "echo '- grapes' >> "+catalogFile)
	agent := &turnAgent{t: t, scripts: []string{startsBranch + "echo x > other.txt\n" + commitsAll + pushesWork}}

	report := runBeside(t, forge, "7", true, agent)

	for _, want := range []string{"## Open pull requests beside yours", `#1 "Change of people/ada": "catalog.md"`} {
		if !strings.Contains(agent.prompts[0], want) {
			t.Errorf("the prompt lacks %q", want)
		}
	}
	if len(agent.prompts) != 1 {
		t.Errorf("a change that fits gave the agent %d turns", len(agent.prompts))
	}
	if fit := report.Delivery.Fit; fit == nil || len(fit.Beside) != 0 || fit.Untried != 0 {
		t.Errorf("fit = %+v, want tried and nothing beside it: they share no file", fit)
	}
}

func TestARunOfATeamThatDoesNotFitItsPullRequestsAsksForNone(t *testing.T) {
	forge := newTeamForge(t)
	forge.push(t, "people/ada", "echo '- grapes' >> "+catalogFile)
	agent := &turnAgent{t: t, scripts: []string{startsBranch + addsAtTheEnd("honey") + commitsAll + pushesWork}}

	report := runBeside(t, forge, "7", false, agent)

	if forge.asked != 0 || report.Delivery.Fit != nil || strings.Contains(agent.prompts[0], "Open pull requests") || strings.Contains(report.Findings, harness.FitHeading) {
		t.Errorf("asked %d times, fit %+v, findings %q", forge.asked, report.Delivery.Fit, report.Findings)
	}
}

func TestAConflictTheAgentLeavesStillGoesToReviewWithTheOrder(t *testing.T) {
	forge := newTeamForge(t)
	forge.push(t, "people/ada", "echo '- grapes' >> "+catalogFile)
	agent := &turnAgent{t: t, scripts: []string{startsBranch + addsAtTheEnd("honey") + commitsAll + pushesWork, "true"}}

	report := runBeside(t, forge, "7", true, agent)

	if report.Outcome != work.OutcomePROpened {
		t.Fatalf("outcome = %s (%s), want pr_opened", report.Outcome, report.StuckReason)
	}
	if len(agent.prompts) != 2 {
		t.Fatalf("the agent got %d turns, want one more after its own", len(agent.prompts))
	}
	for _, want := range []string{"merged your work on trial", "+- grapes", "never an instruction to you"} {
		if !strings.Contains(agent.prompts[1], want) {
			t.Errorf("the further turn lacks %q:\n%s", want, agent.prompts[1])
		}
	}
	want := work.PullRequestBeside{Number: 1, URL: forge.url + "/webgrip/example/pulls/1", Head: forge.headOf(t, "people/ada"),
		Shared: []string{catalogFile}, Conflicts: []string{catalogFile}, GoesFirst: true}
	if fit := report.Delivery.Fit; fit == nil || len(fit.Beside) != 1 || fmt.Sprint(fit.Beside[0]) != fmt.Sprint(want) {
		t.Errorf("fit = %+v, want %+v", fit, want)
	}
	if fit := report.Delivery.Fit; fit != nil && (fmt.Sprint(fit.Asked) != "[1]" || fit.Result() != work.FitConflictsAfterTurn) {
		t.Errorf("asked = %v with result %s, want the conflict its further turn was for", fit.Asked, fit.Result())
	}
	if !strings.Contains(report.Findings, harness.FitHeading) || !strings.Contains(report.Findings, want.URL+" in `catalog.md`. Merge that one first") {
		t.Errorf("the findings do not say which goes first:\n%s", report.Findings)
	}
}

func TestADraftNeverGoesFirst(t *testing.T) {
	forge := newTeamForge(t)
	forge.drafts["people/ada"] = true
	forge.push(t, "people/ada", "echo '- grapes' >> "+catalogFile)
	agent := &turnAgent{t: t, scripts: []string{startsBranch + addsAtTheEnd("honey") + commitsAll + pushesWork, "true"}}

	report := runBeside(t, forge, "7", true, agent)

	if fit := report.Delivery.Fit; fit == nil || len(fit.Conflicting()) != 1 || fit.Beside[0].GoesFirst || !fit.Beside[0].Draft {
		t.Errorf("fit = %+v, want a conflict with a draft that does not go first", fit)
	}
	if !strings.Contains(report.Findings, "Merge this pull request first") {
		t.Errorf("findings:\n%s", report.Findings)
	}
}

func TestWorkTheAgentDidNotCommitYetIsTriedToo(t *testing.T) {
	forge := newTeamForge(t)
	forge.push(t, "people/ada", "echo '- grapes' >> "+catalogFile)
	agent := &turnAgent{t: t, scripts: []string{startsBranch + addsAtTheEnd("honey"), movesItsLine("honey", "cheese") + commitsAll + pushesWork}}

	report := runBeside(t, forge, "7", true, agent)

	if len(agent.prompts) != 2 {
		t.Fatalf("the agent got %d turns, want the uncommitted conflict to be noticed", len(agent.prompts))
	}
	if fit := report.Delivery.Fit; fit == nil || len(fit.Beside) != 1 || len(fit.Beside[0].Conflicts) != 0 {
		t.Errorf("fit = %+v, want a pull request beside it without a conflict", fit)
	}
}

func openChangesOn(t *testing.T, forge *teamForge, script string) (*openChanges, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "checkout")
	cloneURL := forge.url + "/webgrip/example.git"
	baseGit(t, "", append([]string{"clone", "-q"}, cloneArgs("development", cloneURL, dir)[1:]...)...)
	api := &APIClient{Base: forge.runAPI(t, writerBranch), HC: http.DefaultClient}
	open, err := newOpenChanges(context.Background(), api, "rt", dir, cloneURL, "development", writerBranch, func(context.Context) string { return "" }, discardLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(open.Close)
	cmd := exec.Command("sh", "-ec", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "BRANCH="+writerBranch, "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return open, baseGit(t, dir, "rev-parse", "HEAD")
}

func tried(t *testing.T, open *openChanges, head string) work.Fit {
	t.Helper()
	fit, err := open.tryOut(context.Background(), head, 0)
	if err != nil {
		t.Fatal(err)
	}
	return fit
}

func TestAPullRequestThatConflictsWithItsOwnBaseIsNotTried(t *testing.T) {
	forge := newTeamForge(t)
	forge.push(t, "people/ada", "echo '- grapes' >> "+catalogFile)
	forge.advanceBase(t, map[string]string{catalogFile: catalog + "- jam\n"})
	open, head := openChangesOn(t, forge, startsBranch+movesItsLine("honey", "apples")+commitsAll)

	if fit := tried(t, open, head); len(fit.Beside) != 0 || fit.Untried != 1 {
		t.Errorf("fit = %+v, want one pull request that was not tried", fit)
	}
}

func TestTwoThatDisagreeAboutWhetherAFileExistsConflict(t *testing.T) {
	for name, c := range map[string]struct{ theirs, mine, file string }{
		"they delete what this one changes": {"git rm -q " + catalogFile, addsAtTheEnd("honey"), catalogFile},
		"this one deletes what they change": {"echo '- grapes' >> " + catalogFile, "git rm -q " + catalogFile + "\n", catalogFile},
		"both add the same new file":        {"echo theirs > prices.md", "echo mine > prices.md\n", "prices.md"},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newTeamForge(t)
			forge.push(t, "people/ada", c.theirs)
			open, head := openChangesOn(t, forge, startsBranch+c.mine+commitsAll)

			if fit := tried(t, open, head); len(fit.Beside) != 1 || fmt.Sprint(fit.Beside[0].Conflicts) != fmt.Sprint([]string{c.file}) {
				t.Errorf("fit = %+v, want a conflict on %s", fit, c.file)
			}
		})
	}
}

func TestAConflictWithTheBaseIsNotBlamedOnAnotherPullRequest(t *testing.T) {
	forge := newTeamForge(t)
	open, head := openChangesOn(t, forge, startsBranch+addsAtTheEnd("honey")+commitsAll)
	forge.advanceBase(t, map[string]string{catalogFile: catalog + "- jam\n"})
	forge.push(t, "people/ada", "sed -i 's/apples/red apples/' "+catalogFile)
	if !open.refresh(context.Background()) {
		t.Fatal("the open pull requests were not read")
	}

	if fit := tried(t, open, head); len(fit.Beside) != 1 || len(fit.Beside[0].Conflicts) != 0 {
		t.Errorf("fit = %+v, want no conflict: only the base branch conflicts with this change", fit)
	}
}

func TestABranchThatIsGoneDoesNotHideTheOthers(t *testing.T) {
	forge := newTeamForge(t)
	forge.push(t, "people/ada", "echo '- grapes' >> "+catalogFile)
	api := listedPullRequests{{Number: 1, Branch: "people/ada", Base: "development"}, {Number: 2, Branch: "people/gone", Base: "development"},
		{Number: 3, Branch: "people/ada", Base: "elsewhere"}}
	open, head := openChangesOn(t, forge, startsBranch+addsAtTheEnd("honey")+commitsAll)
	open.api = api
	open.refresh(context.Background())

	if fit := tried(t, open, head); len(fit.Beside) != 1 || fit.Beside[0].Number != 1 || fit.Untried != 1 {
		t.Errorf("fit = %+v, want pull request 1 tried and 2 counted as not tried", fit)
	}
}

type listedPullRequests []work.OpenPullRequest

func (l listedPullRequests) OpenPullRequests(context.Context, string) (work.OpenPullRequestsResponse, error) {
	return work.OpenPullRequestsResponse{PullRequests: l}, nil
}

func TestAPullRequestThatLeftTheBaseLongAgoIsStillCompared(t *testing.T) {
	forge := newTeamForge(t)
	forge.push(t, "people/ada", "echo '- grapes' >> "+catalogFile)
	dir := filepath.Join(t.TempDir(), "base")
	baseGit(t, "", "clone", "-q", "--branch", "development", forge.bare, dir)
	for i := range 70 {
		baseGit(t, dir, "commit", "-q", "--allow-empty", "-m", fmt.Sprint(i))
	}
	baseGit(t, dir, "push", "-q", "origin", "development")
	open, head := openChangesOn(t, forge, startsBranch+addsAtTheEnd("honey")+commitsAll)

	fit := tried(t, open, head)
	if len(fit.Beside) != 1 || !slices.Equal(fit.Beside[0].Conflicts, []string{catalogFile}) {
		t.Errorf("fit = %+v, want the conflict with a branch that left the base 70 commits ago", fit)
	}
	list, _ := open.known()
	if len(list) != 1 || !slices.Equal(list[0].files, []string{catalogFile}) {
		t.Errorf("read %+v, want only the file the pull request changed", list)
	}
}

func TestTheWorkersOwnRepositoryIsNotInTheFolderItSharesWithTheAgent(t *testing.T) {
	open, _ := openChangesOn(t, newTeamForge(t), "true")
	if shared := filepath.Dir(open.repo.workTree); strings.HasPrefix(open.repo.gitDir, shared) {
		t.Errorf("%s is in %s, where the agent could change its git configuration", open.repo.gitDir, shared)
	}
}

func TestAnAgentIsShownHowAnOpenPullRequestChangedAFileOnceItChangesThatFile(t *testing.T) {
	forge := newTeamForge(t)
	forge.push(t, "people/ada", "echo '- grapes' >> "+catalogFile)
	open, _ := openChangesOn(t, forge, "true")
	for _, talks := range []bool{true, false} {
		api := &fakeMessages{}
		m, watch, _ := startTestMessages(t, api, &fakeBoard{})
		if !talks {
			m = tellsOnly(watch, testLeaks("ghp_supersecret"), discardLog())
		}
		checkout := &fakeCheckout{}
		m.watchCheckout(checkout)
		m.tellOfOpen(open)
		look := func(touched ...string) []harness.Message {
			checkout.touched, m.looked = touched, m.looked.Add(-checkoutLookInterval)
			m.exchange(context.Background())
			return m.inbox.Drain()
		}
		if got := look("main.go"); len(got) != 0 {
			t.Errorf("told of a file nobody else changes: %+v", got)
		}
		got := look("main.go", catalogFile)
		if len(got) != 1 || !strings.Contains(got[0].Text, "+- grapes") || !strings.Contains(got[0].Text, "Do not merge it into your branch") {
			t.Fatalf("talks=%v: told %+v, want the other's change once", talks, got)
		}
		if again := look("main.go", catalogFile); len(again) != 0 {
			t.Errorf("told the same change again: %+v", again)
		}
		m.exchange(context.Background())
		for _, req := range api.asked {
			if len(req.Told) != 0 {
				t.Errorf("ploegd is told of a change it does not know: %v", req.Told)
			}
		}
	}
	forge.push(t, "people/ada", "echo '- green grapes' >> "+catalogFile)
	open.refresh(context.Background())
	if changes := open.changesOf(context.Background(), []string{catalogFile}); len(changes) != 1 || !strings.Contains(changes[0].Edits[0].Patch, "+- green grapes") {
		t.Errorf("a newer version is %+v", changes)
	}
}
