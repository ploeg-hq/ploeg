package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type openPullsForge struct {
	provider.ForgeProvider
	pulls []provider.PullRequestSummary
	err   error
}

func (f *openPullsForge) ListOpenPullRequests(_ context.Context, repo string) ([]provider.PullRequestSummary, error) {
	if repo != "webgrip/example" {
		return nil, fmt.Errorf("asked for %s", repo)
	}
	return append([]provider.PullRequestSummary(nil), f.pulls...), f.err
}

func (f *openPullsForge) PullRequestSummary(context.Context, string, int) (provider.PullRequestSummary, error) {
	return provider.PullRequestSummary{}, errors.New("not asked for")
}

func fittingServer(t *testing.T, forge provider.ForgeProvider) *Server {
	t.Helper()
	s, _ := messagesServer(t, false)
	s.Forges = map[string]provider.ForgeProvider{"acme": forge}
	s.FitOpenPullRequests = map[string]bool{"bronze": true}
	return s
}

func fittedShift(t *testing.T, externalID string, role store.Role) int64 {
	t.Helper()
	shift := shiftFixture(t, externalID, 10, []store.Role{role})
	if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET target_forge = 'acme', target_owner = 'webgrip', target_repo = 'example',
		target_base_branch = 'development' WHERE external_id = $1`, externalID); err != nil {
		t.Fatal(err)
	}
	return workItemOfShift(t, shift)
}

var (
	builderRole = store.Role{Name: "builder", Writes: true, Cap: 3}
	analystRole = store.Role{Name: "analyst", Cap: 1}
)

func getOpenPullRequests(t *testing.T, s *Server, token string) (int, work.OpenPullRequestsResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+token+"/open-pull-requests", nil))
	var resp work.OpenPullRequestsResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, resp
}

func TestAWritingRunListsTheOpenPullRequestsThatAreNotItsOwn(t *testing.T) {
	pull := func(number int, branch string) provider.PullRequestSummary {
		return provider.PullRequestSummary{Number: number, URL: fmt.Sprintf("https://forge.example/pulls/%d", number), Title: "t", HeadBranch: branch, HeadSHA: "abc", BaseBranch: "development"}
	}
	fork := pull(16, "patch-1")
	fork.FromFork = true
	draft := pull(12, "people/ada")
	draft.Draft = true
	s := fittingServer(t, &openPullsForge{pulls: []provider.PullRequestSummary{
		pull(11, "agent/vik-801"), draft, pull(13, "agent/vik-802"), pull(14, "agent/vik-803"), pull(15, "agent/vik-804"), fork}})
	first := fittedShift(t, "801", analystRole)
	fittedShift(t, "803", analystRole)
	version := fittedShift(t, "804", analystRole)
	if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET version_of = $1 WHERE id = $2`, first, version); err != nil {
		t.Fatal(err)
	}
	own := fittedShift(t, "802", builderRole)
	if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET version_of = $1 WHERE id = $2`, first, own); err != nil {
		t.Fatal(err)
	}
	code, claim := postClaim(t, s.Handler(), claimBody("builder"))
	if code != http.StatusOK || !claim.OpenPullRequests {
		t.Fatalf("claim %d says openPullRequests=%v, want it on", code, claim.OpenPullRequests)
	}

	code, resp := getOpenPullRequests(t, s, claim.RunToken)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	var got []string
	for _, pr := range resp.PullRequests {
		got = append(got, fmt.Sprintf("%d %s draft=%v %s", pr.Number, pr.Branch, pr.Draft, pr.WorkItem))
	}
	want := []string{"14 agent/vik-803 draft=false VIK-803", "12 people/ada draft=true "}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("listed:\n%s\nwant, newest first, without its own, other versions of its task and a fork:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestALongListOfOpenPullRequestsKeepsTheNewestAndCountsTheRest(t *testing.T) {
	forge := &openPullsForge{}
	for i := range work.MaxOpenPullRequests + 7 {
		forge.pulls = append(forge.pulls, provider.PullRequestSummary{Number: i + 1, HeadBranch: fmt.Sprintf("people/%d", i), BaseBranch: "development"})
	}
	s := fittingServer(t, forge)
	fittedShift(t, "801", builderRole)
	_, claim := postClaim(t, s.Handler(), claimBody("builder"))

	_, resp := getOpenPullRequests(t, s, claim.RunToken)

	if len(resp.PullRequests) != work.MaxOpenPullRequests || resp.Omitted != 7 || resp.PullRequests[0].Number != work.MaxOpenPullRequests+7 {
		t.Errorf("listed %d from #%d, omitted %d", len(resp.PullRequests), resp.PullRequests[0].Number, resp.Omitted)
	}
}

func TestOpenPullRequestsAreNotListedWhereTheyAreNotFitted(t *testing.T) {
	for name, c := range map[string]struct {
		role  store.Role
		forge provider.ForgeProvider
		teams map[string]bool
	}{
		"another team":               {builderRole, &openPullsForge{}, map[string]bool{"silver": true}},
		"a reading run":              {analystRole, &openPullsForge{}, map[string]bool{"bronze": true}},
		"a forge that cannot list":   {builderRole, struct{ provider.ForgeProvider }{}, map[string]bool{"bronze": true}},
		"an installation without it": {builderRole, &openPullsForge{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := fittingServer(t, c.forge)
			s.FitOpenPullRequests = c.teams
			fittedShift(t, "801", c.role)
			code, claim := postClaim(t, s.Handler(), claimBody(c.role.Name))
			if code != http.StatusOK || claim.OpenPullRequests {
				t.Fatalf("claim %d says openPullRequests=%v, want it off", code, claim.OpenPullRequests)
			}
			if code, _ := getOpenPullRequests(t, s, claim.RunToken); code != http.StatusNotFound {
				t.Errorf("status %d, want 404", code)
			}
		})
	}
}

func TestAForgeThatDoesNotListOpenPullRequestsNowIsNotAnEmptyList(t *testing.T) {
	s := fittingServer(t, &openPullsForge{err: errors.New("down")})
	fittedShift(t, "801", builderRole)
	_, claim := postClaim(t, s.Handler(), claimBody("builder"))
	if code, _ := getOpenPullRequests(t, s, claim.RunToken); code != http.StatusBadGateway {
		t.Errorf("status %d, want 502", code)
	}
}

func TestADeliveredFitIsServedToAnOperatorAndRefusedWhenOutOfBounds(t *testing.T) {
	s := fittingServer(t, &openPullsForge{})
	consumers, operator := operatorTestConsumers(t, []string{"bronze"}, false)
	s.OperatorConfig = OperatorConfig{Consumers: consumers, Teams: map[string][]string{"bronze": {"builder"}}}
	id := fittedShift(t, "801", builderRole)
	_, claim := postClaim(t, s.Handler(), claimBody("builder"))
	head, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	report := func(asked []int, beside ...work.PullRequestBeside) int {
		body, err := json.Marshal(map[string]any{"outcome": "pr_opened", "summary": "done", "links": []string{"https://forge.example/webgrip/example/pulls/15"},
			"delivery": map[string]any{"forge": "acme", "repository": "webgrip/example", "branch": "agent/vik-801", "observed": "opened", "number": 15,
				"url": "https://forge.example/webgrip/example/pulls/15", "base": "development", "head": head, "fit": work.Fit{Beside: beside, Untried: 2, Asked: asked}}})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+claim.RunToken+"/outcome", strings.NewReader(string(body))))
		return rec.Code
	}
	if code := report(nil, work.PullRequestBeside{Number: 12, Shared: []string{"a.go"}}); code != http.StatusBadRequest {
		t.Fatalf("a trial merge without its head was answered %d, want 400", code)
	}
	for name, asked := range map[string][]int{"no number": {0}, "too many": make([]int, work.MaxFitTrials+1)} {
		if code := report(asked); code != http.StatusBadRequest {
			t.Errorf("asked with %s was answered %d, want 400", name, code)
		}
	}
	conflict := work.PullRequestBeside{Number: 12, URL: "https://forge.example/pulls/12", Head: other, Shared: []string{"a.go", "b.go"}, Conflicts: []string{"a.go"}, GoesFirst: true}
	if code := report([]int{12}, conflict); code >= 300 {
		t.Fatalf("outcome answered %d", code)
	}

	raw := operatorSchemaGET(t, s, operator, fmt.Sprintf("work-items/%d", id))
	var detail struct {
		Item struct {
			PullRequest *store.OperatorPullRequest `json:"pullRequest"`
		} `json:"item"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	fit := detail.Item.PullRequest.Fit
	if fit == nil || fit.HeadSHA != head || fit.CheckedAt.IsZero() || fit.Untried != 2 || fmt.Sprint(fit.Asked) != "[12]" || len(fit.Beside) != 1 || fmt.Sprint(fit.Beside[0]) != fmt.Sprint(conflict) {
		t.Errorf("fit = %+v, want what the Run reported", fit)
	}

	var summary struct {
		Totals store.OperatorSummaryTotals `json:"totals"`
	}
	if err := json.Unmarshal(operatorSchemaGET(t, s, operator, "summary"), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Totals.Fits != (store.OperatorFitCounts{Tried: 1, ConflictsAfterTurn: 1}) {
		t.Errorf("summary fits = %+v, want the one delivery that still conflicts", summary.Totals.Fits)
	}
	requireLines(t, scrape(t, s.Handler()),
		"# TYPE ploeg_pull_request_fits_total counter",
		`ploeg_pull_request_fits_total{team="bronze",role="builder",result="conflicts_after_turn"} 1`,
		`ploeg_pull_request_fits_total{team="bronze",role="builder",result="fits"} 0`,
		"# TYPE ploeg_pull_request_conflicts_total counter",
	)
}
