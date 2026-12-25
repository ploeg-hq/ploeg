package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/target"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type connectionsBody struct {
	CheckedAt    *time.Time `json:"checkedAt"`
	Repositories []struct {
		Key       string     `json:"key"`
		Label     *string    `json:"label"`
		Forge     string     `json:"forge"`
		Readiness string     `json:"readiness"`
		Reason    string     `json:"reason"`
		LastEvent *time.Time `json:"lastForgeEventAt"`
		Boards    []string   `json:"boards"`
	} `json:"repositories"`
	Boards []struct {
		Name      string  `json:"name"`
		ProjectID *string `json:"projectId"`
		Team      *string `json:"team"`
		Webhook   string  `json:"webhook"`
		Teams     []struct {
			Team      string `json:"team"`
			Assignees []struct {
				Username string `json:"username"`
				Shared   *bool  `json:"shared"`
			} `json:"assignees"`
		} `json:"teams"`
	} `json:"boards"`
}

var directTarget = work.Target{Forge: "forgejo", Owner: "webgrip", Repo: "site", BaseBranch: "main"}

func connectionsServer(t *testing.T, teams []string) (*Server, string, *fakeForge) {
	t.Helper()
	forge := readyForge()
	forge.set("webgrip/homelab-cluster", provider.RepositoryState{AgentsFile: false, Branch: "main"})
	forge.set("webgrip/site", provider.RepositoryState{AgentsFile: true})
	gated := map[string]work.Target{"app": appTarget, "homelab-cluster": homelabTarget, "webgrip/site@main": directTarget}
	c := &Connections{
		Repositories: []ConnectionRepository{
			{Key: "app", Label: "app", Target: appTarget},
			{Key: "homelab-cluster", Label: "homelab-cluster", Target: homelabTarget},
			{Key: "webgrip/site@main", Target: directTarget},
		},
		Boards: []ConnectionBoard{
			{Tracker: "vikunja", Name: "Product", Default: "app", Allow: []string{"homelab-cluster"}},
			{Tracker: "vikunja", Name: "Site", Repository: "webgrip/site@main"},
			{Tracker: "vikunja", Name: "Bench", ID: "49", Team: "bronze", Repository: "webgrip/site@main"},
			{Tracker: "clickup", Name: "Client list", ID: "901", Default: "app"},
		},
		Readiness: target.NewGate(gated, map[string]provider.RepositoryInspector{"forgejo": forge}),
	}
	c.RefreshReadiness(context.Background())
	consumers, token := operatorTestConsumers(t, teams, false)
	s := &Server{Store: testStore, Connections: c, OperatorConfig: OperatorConfig{
		Consumers:     consumers,
		TeamAssignees: map[string][]string{"bronze": {"bronze"}, "silver": {"silver", "silver-2"}},
	}}
	return s, token, forge
}

func readConnections(t *testing.T, s *Server, token string) connectionsBody {
	t.Helper()
	var body connectionsBody
	if err := json.Unmarshal(operatorSchemaGET(t, s, token, "connections"), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestConnectionsSayWhichRepositoriesAreReadyAndWhoRoutesThere(t *testing.T) {
	reset(t)
	if err := testStore.AuditForgeEvent(context.Background(), "forgejo", store.ForgeEventAudit{Kind: "pr_opened", Repo: "WebGrip/App", PR: 4}); err != nil {
		t.Fatal(err)
	}
	s, token, _ := connectionsServer(t, []string{AllTeams})

	body := readConnections(t, s, token)
	if len(body.Repositories) != 3 {
		t.Fatalf("repositories = %+v, want three", body.Repositories)
	}
	app, homelab, site := body.Repositories[0], body.Repositories[1], body.Repositories[2]
	if app.Readiness != "ready" || app.Label == nil || *app.Label != "app" || app.LastEvent == nil ||
		strings.Join(app.Boards, ",") != "Product,Client list" || app.Forge != "forgejo" {
		t.Errorf("app = %+v, want ready, labelled, reached by Product and Client list, with a forge event", app)
	}
	if homelab.Readiness != "not_ready" || !strings.Contains(homelab.Reason, "AGENTS.md") || homelab.LastEvent != nil ||
		strings.Join(homelab.Boards, ",") != "Product" {
		t.Errorf("homelab = %+v, want not ready for a missing AGENTS.md and no forge event", homelab)
	}
	if site.Label != nil || site.Readiness != "ready" || strings.Join(site.Boards, ",") != "Site,Bench" {
		t.Errorf("site = %+v, want an unlabelled repository two boards name directly", site)
	}
}

func TestConnectionsReportEachBoardsWebhookAndWhoCanSeeIt(t *testing.T) {
	reset(t)
	s, token, _ := connectionsServer(t, []string{AllTeams})

	before := readConnections(t, s, token)
	if before.CheckedAt != nil || before.Boards[0].Webhook != BoardWebhookUnchecked || before.Boards[0].Teams[1].Assignees[0].Shared != nil {
		t.Fatalf("before the first check = %+v, want unchecked boards and unknown shares", before.Boards[0])
	}

	at := time.Date(2026, 10, 19, 9, 0, 0, 0, time.UTC)
	s.Connections.RecordBoards("vikunja", map[string]BoardWiring{
		"Product": {ProjectID: "10", Webhook: BoardWebhookPresent, Shared: []string{"bronze", "silver"}},
		"Site":    {Webhook: BoardWebhookUnresolved},
		"#49":     {ProjectID: "49", Webhook: BoardWebhookMissing, Shared: []string{}},
	}, at)
	body := readConnections(t, s, token)
	if body.CheckedAt == nil || !body.CheckedAt.Equal(at) || len(body.Boards) != 4 {
		t.Fatalf("checked view = %+v", body)
	}
	product := body.Boards[0]
	if product.Webhook != BoardWebhookPresent || product.ProjectID == nil || *product.ProjectID != "10" || len(product.Teams) != 2 {
		t.Fatalf("product = %+v", product)
	}
	silver := product.Teams[1]
	if silver.Team != "silver" || *silver.Assignees[0].Shared != true || *silver.Assignees[1].Shared != false {
		t.Errorf("silver on Product = %+v, want silver shared and silver-2 not", silver)
	}
	if body.Boards[1].Webhook != BoardWebhookUnresolved || body.Boards[1].Teams[0].Assignees[0].Shared != nil {
		t.Errorf("site = %+v, want unresolved with unknown shares", body.Boards[1])
	}
	bench := body.Boards[2]
	if bench.Webhook != BoardWebhookMissing || len(bench.Teams) != 1 || bench.Teams[0].Team != "bronze" || *bench.Teams[0].Assignees[0].Shared {
		t.Errorf("bench = %+v, want a missing webhook and only its pinned Team, unshared", bench)
	}
	if body.Boards[3].Webhook != BoardWebhookUnchecked {
		t.Errorf("clickup board = %+v, want unchecked before its tracker is checked", body.Boards[3])
	}

	later := at.Add(time.Minute)
	s.Connections.RecordBoards("clickup", map[string]BoardWiring{
		"#901": {ProjectID: "901", Webhook: BoardWebhookPresent, Shared: []string{"silver"}},
	}, later)
	body = readConnections(t, s, token)
	if clickup := body.Boards[3]; clickup.Webhook != BoardWebhookPresent || *clickup.Teams[1].Assignees[0].Shared != true {
		t.Errorf("clickup board = %+v, want its own check's webhook and shares", clickup)
	}
	if body.Boards[2].Webhook != BoardWebhookMissing {
		t.Errorf("a ClickUp check replaced the Vikunja wiring: %+v", body.Boards[2])
	}
	if body.CheckedAt == nil || !body.CheckedAt.Equal(at) {
		t.Errorf("checkedAt = %v; want the oldest tracker check, %v", body.CheckedAt, at)
	}
}

func TestConnectionsStayInsideTheConsumersTeams(t *testing.T) {
	reset(t)
	s, token, _ := connectionsServer(t, []string{"silver"})
	body := readConnections(t, s, token)
	for _, b := range body.Boards {
		if b.Name == "Bench" {
			t.Errorf("silver sees the board pinned to bronze: %+v", b)
		}
		for _, team := range b.Teams {
			if team.Team != "silver" {
				t.Errorf("silver sees team %q on %s", team.Team, b.Name)
			}
		}
	}
	if len(body.Boards) != 3 {
		t.Errorf("boards = %d, want 3", len(body.Boards))
	}
	if site := body.Repositories[2]; strings.Join(site.Boards, ",") != "Site" {
		t.Errorf("site boards = %v, want only the board silver can see", site.Boards)
	}
}

func TestConnectionsRecheckARepositoryThatWasNotReady(t *testing.T) {
	reset(t)
	s, token, forge := connectionsServer(t, []string{AllTeams})
	forge.set("webgrip/homelab-cluster", provider.RepositoryState{AgentsFile: true})
	if got := readConnections(t, s, token).Repositories[1]; got.Readiness != "ready" || got.Reason != "" {
		t.Errorf("homelab after AGENTS.md landed = %+v, want ready", got)
	}
	forge.mu.Lock()
	forge.down = true
	forge.mu.Unlock()
	s.Connections.RefreshReadiness(context.Background())
	if got := readConnections(t, s, token).Repositories[0]; got.Readiness != "unknown" || got.Reason == "" {
		t.Errorf("app with the forge down = %+v, want unknown with a reason", got)
	}
}

func laterViews(gate *target.Gate) func() {
	var passed atomic.Int64
	gate.Now = func() time.Time { return time.Now().Add(time.Duration(passed.Load())) }
	return func() { passed.Add(int64(time.Minute)) }
}

func TestConnectionsAskTheForgeAgainOnceAClaimFoundTheRepositoryUnready(t *testing.T) {
	reset(t)
	s, token, forge := connectionsServer(t, []string{AllTeams})
	s.Readiness = target.NewGate(map[string]work.Target{"app": appTarget}, map[string]provider.RepositoryInspector{"forgejo": forge})
	s.Readiness.Load(context.Background())
	later := laterViews(s.Connections.Readiness)
	setDown := func(down bool) {
		forge.mu.Lock()
		defer forge.mu.Unlock()
		forge.down = down
	}
	setDown(true)
	if got := readConnections(t, s, token).Repositories[0]; got.Readiness != "ready" {
		t.Errorf("app before any claim = %+v, want the hourly verdict", got)
	}
	s.Readiness.Check(context.Background(), "app")
	if got := readConnections(t, s, token).Repositories[0]; got.Readiness != "unknown" || got.Reason == "" {
		t.Errorf("app after a claim could not read the forge = %+v, want unknown with a reason", got)
	}
	setDown(false)
	later()
	if got := readConnections(t, s, token).Repositories[0]; got.Readiness != "ready" || got.Reason != "" {
		t.Errorf("app with the forge back = %+v, want ready without waiting for a claim", got)
	}
}

func TestConnectionsWithoutConfigurationAreEmpty(t *testing.T) {
	reset(t)
	consumers, token := operatorTestConsumers(t, []string{AllTeams}, false)
	s := &Server{Store: testStore, OperatorConfig: OperatorConfig{Consumers: consumers}}
	body := readConnections(t, s, token)
	if body.Repositories == nil || body.Boards == nil || len(body.Repositories)+len(body.Boards) != 0 || body.CheckedAt != nil {
		t.Errorf("unconfigured view = %+v, want empty lists", body)
	}
}

func TestConnectionsAcceptNoQueryParameters(t *testing.T) {
	consumers, token := operatorTestConsumers(t, []string{AllTeams}, false)
	s := &Server{OperatorConfig: OperatorConfig{Consumers: consumers}}
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/api/v1/operator/connections?team=silver", 400},
		{"POST", "/api/v1/operator/connections", 405},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.operatorHandler().ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s %s = %d %s, want %d", tc.method, tc.path, w.Code, w.Body, tc.status)
		}
	}
	w := httptest.NewRecorder()
	s.operatorHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/operator/connections", nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous read = %d, want 401", w.Code)
	}
}

func TestConnectionsListARepositoryRegisteredAtRuntimeUntilItTakesNoWork(t *testing.T) {
	rig := newTargetRig(t, nil, AttributionProven)
	rig.register(t, `{"connection":"gh-acme","repository":"acme/app","key":"app"}`)
	rig.register(t, `{"connection":"gh-acme","repository":"acme/bare","key":"bare"}`)

	body := readConnections(t, rig.server, rig.consumer)
	if len(body.Repositories) != 2 {
		t.Fatalf("repositories = %+v, want the two registered at runtime", body.Repositories)
	}
	app, bare := body.Repositories[0], body.Repositories[1]
	if app.Key != "app" || app.Label == nil || *app.Label != "app" || app.Readiness != "ready" {
		t.Errorf("app = %+v, want ready under its key and label", app)
	}
	if bare.Key != "bare" || bare.Readiness != "not_ready" || !strings.Contains(bare.Reason, "AGENTS.md") {
		t.Errorf("bare = %+v, want not ready for a missing AGENTS.md", bare)
	}
	if got := readConnections(t, rig.server, rig.reader).Repositories; len(got) != 0 {
		t.Errorf("a consumer that reaches neither target reads %+v, want none", got)
	}

	rig.svc.Static["app"] = work.Target{Owner: "acme", Repo: "app"}
	if err := rig.svc.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, repository := range readConnections(t, rig.server, rig.consumer).Repositories {
		if repository.Key == "app" {
			t.Errorf("a shadowed target is still listed: %+v", repository)
		}
	}
}

func meeting(size int) (arrive func(), alone func() bool) {
	var mu sync.Mutex
	var gaveUp bool
	waiting, everyone := 0, make(chan struct{})
	arrive = func() {
		mu.Lock()
		if waiting++; waiting == size {
			close(everyone)
		}
		mu.Unlock()
		select {
		case <-everyone:
		case <-time.After(time.Second):
			mu.Lock()
			gaveUp = true
			mu.Unlock()
		}
	}
	return arrive, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return gaveUp
	}
}

func registerUnready(t *testing.T, rig *targetRig, connection string, count int) {
	t.Helper()
	for i := range count {
		repo := fmt.Sprintf("team/bare-%d", i)
		rig.forge.add(nil, grantRepo{ID: int64(300 + i), FullName: repo, Push: true})
		rig.register(t, fmt.Sprintf(`{"connection":%q,"repository":%q,"key":"bare-%d"}`, connection, repo, i))
	}
}

func TestUnreadyRepositoriesAreReadSideBySideSoAPersonDoesNotWaitForTheSum(t *testing.T) {
	const count = 6
	rig := newTargetRig(t, nil, AttributionProven)
	rig.svc.Minting["forgejo"] = true
	registerUnready(t, rig, "fj-team", count)
	for path, listed := range map[string]string{"/api/v1/operator/connections": "repositories", targetsPath: "targets"} {
		arrive, alone := meeting(count)
		rig.forge.arrive = func(r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/AGENTS.md") {
				arrive()
			}
		}
		code, out := rig.call("GET", path, rig.consumer, "")
		if code != 200 {
			t.Fatalf("%s = %d %v", path, code, out)
		}
		if alone() {
			t.Errorf("%s read the repositories one after another", path)
		}
		var keys []string
		for _, v := range out[listed].([]any) {
			if key := v.(map[string]any)["key"].(string); strings.HasPrefix(key, "bare-") {
				keys = append(keys, key)
			}
		}
		if !slices.IsSorted(keys) || len(keys) != count {
			t.Errorf("%s lists %v, want the %d repositories in the order of their keys", path, keys, count)
		}
	}
}

func TestATokenRenewedForOneRepositoryIsUsedForEveryRepositoryItWasRefusedTo(t *testing.T) {
	const count = 4
	rig := newTargetRig(t, nil, AttributionProven)
	rig.svc.Minting["forgejo"] = true
	registerUnready(t, rig, "fj-team", count)
	rig.conns.giveToken("fj-team", "revoked")
	arrive, _ := meeting(count)
	rig.forge.arrive = func(r *http.Request) {
		if strings.HasSuffix(r.Header.Get("Authorization"), "revoked") {
			arrive()
		}
	}
	var renewals atomic.Int32
	rig.conns.recheck = func(id string) bool {
		if renewals.Add(1) > 1 {
			return false
		}
		time.Sleep(100 * time.Millisecond)
		rig.conns.giveToken(id, "forgejo-oauth-token")
		return true
	}
	for _, repo := range readConnections(t, rig.server, rig.consumer).Repositories {
		if repo.Readiness != "not_ready" || !strings.Contains(repo.Reason, "AGENTS.md") {
			t.Errorf("%s = %s %q, want what the forge says once the token was renewed", repo.Key, repo.Readiness, repo.Reason)
		}
	}
	if n := renewals.Load(); n != 1 {
		t.Errorf("the connection was checked %d times for %d repositories, want once", n, count)
	}
}

func TestAViewGivesUpOnASlowForgeBeforeItsConsumersGiveUpOnPloeg(t *testing.T) {
	const consumersWait = 5 * time.Second
	if connectionReadinessTimeout >= consumersWait {
		t.Errorf("a slow forge may hold the view for %s, while a consumer such as ploeg mcp stops waiting after %s", connectionReadinessTimeout, consumersWait)
	}
}
