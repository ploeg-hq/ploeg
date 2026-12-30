package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/computertunnel"
	"github.com/ploeg-hq/ploeg/pkg/config"
	"github.com/ploeg-hq/ploeg/pkg/credentialgateway"
	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
	"github.com/ploeg-hq/ploeg/pkg/kubeauth"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type noPods struct{}

func (noPods) PodsAt(context.Context, string, string, string) ([]kubeauth.Pod, error) {
	return nil, nil
}

// computerRig is ploegd behind a real credential gateway, whose computer
// listener people's own computers reach. No pod of the cluster runs.
type computerRig struct {
	selectionFixture
	relay *httptest.Server
	forge *httptest.Server

	mu         sync.Mutex
	forgeAuths []string
}

func newComputerRig(t *testing.T) *computerRig {
	t.Helper()
	rig := &computerRig{selectionFixture: newSelectionFixture(t)}
	s := rig.server
	gateways, err := NewCredentialGateways(`[{"namespace":"runs","serviceAccount":"gw","teams":["bronze"]},{"namespace":"other","serviceAccount":"gw","teams":["silver"]}]`,
		fakeReviewer{runsGatewayToken: "system:serviceaccount:runs:gw", otherGatewayToken: "system:serviceaccount:other:gw"}, []byte(strings.Repeat("s", 32)))
	if err != nil {
		t.Fatal(err)
	}
	s.CredentialGateways, s.ForgeCreds = gateways, mintingBroker{}
	rig.forge = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.forgeAuths = append(rig.forgeAuths, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(rig.forge.Close)
	s.ClaimForges = &ForgeDirectory{Default: "forgejo", Forges: map[string]ClaimForge{"forgejo": {Dialect: "forgejo", PloegdURL: rig.forge.URL}}}
	file := filepath.Join(t.TempDir(), "pods.json")
	pods := `[{"team":"bronze","role":"builder","harness":"openhands","pod":{"spec":{"containers":[{"name":"worker"}]}}},
		{"team":"bronze","role":"builder","harness":"acp/opencode","pod":{"spec":{"containers":[{"name":"opencode"}]}}},
		{"team":"bronze","role":"reviewer","harness":"openhands","pod":{"spec":{"containers":[{"name":"worker"}]}}}]`
	if err := os.WriteFile(file, []byte(pods), 0o600); err != nil {
		t.Fatal(err)
	}
	if s.OperatorConfig.ComputerPods, err = ReadComputerPods(file, gateways.Gates); err != nil {
		t.Fatal(err)
	}
	rig.engine.Selections = s.selections()

	ploegd := httptest.NewServer(s.Handler())
	t.Cleanup(ploegd.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte(runsGatewayToken), 0o600); err != nil {
		t.Fatal(err)
	}
	gateway, err := credentialgateway.New(credentialgateway.Config{Namespace: "runs", PloegdURL: ploegd.URL, TokenFile: token,
		Bootstraps: map[string]string{"bronze--builder": rig.bootstrap}, Pods: noPods{}, ScratchDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	rig.relay = httptest.NewServer(gateway.ComputerHandler())
	t.Cleanup(rig.relay.Close)
	return rig
}

func onComputer(requestID, role, harness string) map[string]any {
	choice := map[string]any{"role": role, "runsOn": work.RunsOnOwnComputer}
	if harness != "" {
		choice["harness"] = harness
	}
	body := admissionBody(requestID)
	body["roles"] = []map[string]any{choice}
	return body
}

func (r *computerRig) admit(t *testing.T, requestID string) int64 {
	t.Helper()
	_, id := r.admitSelection(t, onComputer(requestID, "builder", ""), http.StatusCreated)
	return id
}

func (r *computerRig) post(t *testing.T, person string, id int64, action string, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := operatorExecutionRequest(r.server, "POST", fmt.Sprintf("/api/v1/operator/work-items/%d/%s", id, action), r.token, person, nil)
	if w.Code != status {
		t.Fatalf("%s: %d %s, want %d", action, w.Code, w.Body, status)
	}
	validOperatorResponse(t, w)
	return w
}

func (r *computerRig) refused(t *testing.T, person string, id int64, action string, status int, code string) {
	t.Helper()
	if got := operatorErrorCode(t, r.post(t, person, id, action, status)); got != code {
		t.Fatalf("%s refused with %q, want %q", action, got, code)
	}
}

func (r *computerRig) start(t *testing.T, id int64) computerRunResponse {
	t.Helper()
	var out computerRunResponse
	if err := json.Unmarshal(r.post(t, "alice", id, "computer-run", http.StatusOK).Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *computerRig) waiting(t *testing.T, id int64) *store.OperatorClientWait {
	t.Helper()
	var detail struct {
		Item store.OperatorItem `json:"item"`
	}
	if err := json.Unmarshal(operatorSchemaGET(t, r.server, r.token, fmt.Sprintf("work-items/%d", id)), &detail); err != nil {
		t.Fatal(err)
	}
	return detail.Item.WaitingForClient
}

// sandbox is the Run pod on a person's computer: it knows its session's id
// and four addresses, and reaches them only through the tunnel.
type sandbox struct {
	id         string
	ploegd     *httptest.Server
	forge      *httptest.Server
	capability string
	runToken   string
}

func (r *computerRig) sandbox(t *testing.T, started computerRunResponse) *sandbox {
	t.Helper()
	cfg, err := computertunnel.ParseConfig(r.relay.URL, started.Session.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	box := &sandbox{id: started.Session.ID,
		ploegd: httptest.NewServer(computertunnel.Handler(cfg, "ploegd", computertunnel.Transport())),
		forge:  httptest.NewServer(computertunnel.Handler(cfg, "forge", computertunnel.Transport()))}
	t.Cleanup(box.ploegd.Close)
	t.Cleanup(box.forge.Close)
	return box
}

func (b *sandbox) call(t *testing.T, base *httptest.Server, method, path, body string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(method, base.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Ploeg-Worker-ID", b.id)
	if b.capability != "" {
		req.Header.Set("Authorization", "Bearer "+b.capability)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw), resp.Header.Get(gatewaycontract.RefusalHeader)
}

func (b *sandbox) claim(t *testing.T, harness, profile string) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"team": "bronze", "role": "builder", "harness": harness, "harnessProfile": profile})
	code, raw, _ := b.call(t, b.ploegd, http.MethodPost, "/api/v1/claim", string(body))
	var claimed map[string]any
	if code == http.StatusOK {
		if err := json.Unmarshal([]byte(raw), &claimed); err != nil {
			t.Fatal(err)
		}
		b.capability, _ = claimed["controlToken"].(string)
		b.runToken, _ = claimed["runToken"].(string)
	}
	return code, claimed
}

func TestTheTeamsReadSaysWhichHarnessesAPersonsComputerRuns(t *testing.T) {
	rig := newComputerRig(t)
	offered := func(role string) []string {
		var keys []string
		for _, h := range selectionTeamsRole(t, rig.selectionFixture, role)["harnesses"].([]any) {
			if entry := h.(map[string]any); entry["ownComputer"] == true {
				keys = append(keys, entry["key"].(string))
			}
		}
		return keys
	}
	if got := offered("builder"); !slices.Equal(got, []string{"openhands", "acp/opencode"}) {
		t.Errorf("builder runs %v on a person's computer", got)
	}
	if got := offered("reviewer"); got != nil {
		t.Errorf("reviewer runs %v on a person's computer; they would review their own work", got)
	}
}

func TestOnlyAnOfferedHarnessOfAWritingRoleRunsOnAPersonsComputer(t *testing.T) {
	rig := newComputerRig(t)
	withItemHarness := onComputer("req", "builder", "")
	withItemHarness["harness"] = "acp/openhands"
	inTrial := admissionBody("req")
	inTrial["roles"] = []map[string]any{{"role": "builder", "whenStuck": map[string]any{"harness": "acp/opencode", "runsOn": work.RunsOnOwnComputer}}}
	elsewhere := admissionBody("req")
	elsewhere["roles"] = []map[string]any{{"role": "builder", "runsOn": "the-moon"}}
	for name, tc := range map[string]struct {
		body   map[string]any
		status int
		code   string
	}{
		"a Role that reads":                        {onComputer("req", "reviewer", ""), 422, "own_computer_not_offered"},
		"a Harness without a pod":                  {onComputer("req", "builder", "acp/openhands"), 422, "own_computer_not_offered"},
		"the Work Item's Harness without a pod":    {withItemHarness, 422, "own_computer_not_offered"},
		"the agent that goes on when one is stuck": {inTrial, 400, "invalid_admission"},
		"another place":                            {elsewhere, 400, "invalid_admission"},
	} {
		if w, _ := rig.admitSelection(t, tc.body, tc.status); operatorErrorCode(t, w) != tc.code {
			t.Errorf("%s: %s, want %s", name, w.Body, tc.code)
		}
	}
	rig.server.OperatorConfig.ComputerPods = nil
	if w, _ := rig.admitSelection(t, onComputer("req", "builder", ""), 422); operatorErrorCode(t, w) != "own_computer_not_offered" {
		t.Errorf("an installation that offers no computer answers %s", w.Body)
	}
	if n := countRows(t, `SELECT count(*) FROM work_items`); n != 0 {
		t.Errorf("%d Work Items after refusals", n)
	}
}

func TestARunForAPersonsComputerWaitsForThemAndNoPodOfTheClusterClaimsIt(t *testing.T) {
	rig := newComputerRig(t)
	id := rig.admit(t, "req-wait")
	wait := rig.waiting(t, id)
	if wait == nil || wait.RunsOn == nil || *wait.RunsOn != work.RunsOnOwnComputer || wait.Harness == nil || *wait.Harness != "openhands" || wait.ActsFor == nil || *wait.ActsFor != "alice" {
		t.Fatalf("waitingForClient = %+v, want alice's computer running openhands", wait)
	}
	if want := store.ClientWaitMessage(store.CarrierOwnComputer, "alice", ""); wait.Message != want {
		t.Errorf("message = %q, want %q", wait.Message, want)
	}
	if n, err := testStore.PendingRunsFor(context.Background(), "bronze", "builder", "openhands"); err != nil || n != 0 {
		t.Errorf("PendingRunsFor = %d, %v; the scaler must start no pod", n, err)
	}
	rig.server.CredentialGateways = nil
	if code, _ := rig.claim(t, "openhands", ""); code != http.StatusNoContent {
		t.Errorf("a worker on the cluster claims a person's Run: %d", code)
	}
	rig.refused(t, "alice", id, "claim", http.StatusConflict, "no_client_run")
	rig.refused(t, "bob", id, "computer-run", http.StatusForbidden, "not_your_run")
	rig.refused(t, "bob", id, "computer-run/to-cluster", http.StatusForbidden, "not_your_run")
	if got := runStates(t, id); got != "pending" {
		t.Errorf("runs = %q after the refusals", got)
	}
}

func TestAPersonsComputerRunsTheRunLikeThePodOfTheCluster(t *testing.T) {
	rig := newComputerRig(t)
	other := rig.admit(t, "req-other")
	id := rig.admit(t, "req-run")
	started := rig.start(t, id)
	if started.Harness != "openhands" || started.Run.ActsFor != "alice" || !started.Run.Writes || !strings.Contains(string(started.Pod), `"worker"`) {
		t.Fatalf("computer-run = %+v", started)
	}
	if got := runStates(t, id); got != "pending" {
		t.Fatalf("runs = %q; a computer that fetches images must cost nothing", got)
	}
	if n := countRows(t, `SELECT count(*) FROM audit_log WHERE detail::text LIKE '%`+started.Session.Ticket+`%'`); n != 0 {
		t.Error("the audit log holds a ticket")
	}
	box := rig.sandbox(t, started)
	if code, _ := box.claim(t, "acp", "opencode"); code != http.StatusNoContent {
		t.Fatalf("another Harness than the Run's claims with its ticket: %d", code)
	}
	code, claimed := box.claim(t, "openhands", "")
	if code != http.StatusOK || claimed["credentialGateway"] != true {
		t.Fatalf("claim = %d %v", code, claimed)
	}
	if got := claimed["workItem"].(map[string]any)["id"]; fmt.Sprint(got) != fmt.Sprint(id) {
		t.Fatalf("claimed Work Item %v, want %d and never the older %d", got, id, other)
	}
	if raw, _ := json.Marshal(claimed); strings.Contains(string(raw), "minted-for-this-run") || strings.Contains(string(raw), started.Session.Ticket) {
		t.Fatalf("the pod got a credential: %s", raw)
	}
	if again, _ := box.claim(t, "openhands", ""); again != http.StatusNoContent {
		t.Errorf("one session claims twice: %d", again)
	}
	if code, body, reason := box.call(t, box.ploegd, http.MethodPost, "/api/v1/runs/"+box.runToken+"/renew", "{}"); code != http.StatusOK {
		t.Fatalf("renew = %d %s %s", code, body, reason)
	}
	if code, body, reason := box.call(t, box.forge, http.MethodGet, "/api/v1/repos/webgrip/app/pulls", ""); code != http.StatusOK {
		t.Fatalf("the Run's own repository = %d %s %s", code, body, reason)
	}
	if len(rig.forgeAuths) != 1 || !strings.Contains(rig.forgeAuths[0], "minted-for-this-run") {
		t.Errorf("the forge saw %v, want the credential the gateway attached", rig.forgeAuths)
	}
	for path, want := range map[string]string{"/api/v1/repos/webgrip/other/pulls": "outside_repository", "/api/v1/user/tokens": ""} {
		if code, _, reason := box.call(t, box.forge, http.MethodGet, path, ""); code != http.StatusForbidden || (want != "" && reason != want) {
			t.Errorf("%s = %d %q, want a refusal", path, code, reason)
		}
	}
	if code, _, reason := box.call(t, box.ploegd, http.MethodGet, "/api/v1/operator/teams", ""); code != http.StatusForbidden || reason != gatewaycontract.RefusedRoute {
		t.Errorf("the operator API = %d %q", code, reason)
	}
	if code, body, reason := box.call(t, box.ploegd, http.MethodPost, "/api/v1/runs/"+box.runToken+"/outcome",
		`{"outcome":"stuck","stuckReason":"no such file","summary":"stopped"}`); code != http.StatusNoContent {
		t.Fatalf("outcome = %d %s %s", code, body, reason)
	}
	if got := runStates(t, id); !strings.HasPrefix(got, "finished") {
		t.Errorf("runs = %q after the outcome", got)
	}
}

func TestANewStartEndsTheTicketBeforeIt(t *testing.T) {
	rig := newComputerRig(t)
	id := rig.admit(t, "req-again")
	first, second := rig.start(t, id), rig.start(t, id)
	if first.Session.Ticket == second.Session.Ticket || first.Session.ID == second.Session.ID {
		t.Fatal("two starts share a ticket or an id")
	}
	old := rig.sandbox(t, first)
	if code, _, reason := old.call(t, old.ploegd, http.MethodPost, "/api/v1/claim", `{"team":"bronze","role":"builder","harness":"openhands"}`); code != http.StatusForbidden || reason != gatewaycontract.RefusedTicket {
		t.Errorf("the first ticket = %d %q", code, reason)
	}
	box := rig.sandbox(t, second)
	if code, _ := box.claim(t, "openhands", ""); code != http.StatusOK {
		t.Fatalf("the second ticket claims %d", code)
	}
	rig.refused(t, "alice", id, "computer-run", http.StatusConflict, "already_running")
	rig.refused(t, "alice", id, "computer-run/to-cluster", http.StatusConflict, "already_running")
}

func TestATicketNobodyClaimedWithInTimeOpensNothing(t *testing.T) {
	rig := newComputerRig(t)
	id := rig.admit(t, "req-late")
	started := rig.start(t, id)
	if time.Until(started.Session.ClaimBy) < 50*time.Minute {
		t.Errorf("a slow network has until %v to fetch the images", started.Session.ClaimBy)
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE computer_sessions SET claim_by = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	box := rig.sandbox(t, started)
	if code, _, reason := box.call(t, box.ploegd, http.MethodPost, "/api/v1/claim", `{"team":"bronze","role":"builder","harness":"openhands"}`); code != http.StatusForbidden || reason != gatewaycontract.RefusedTicket {
		t.Errorf("a late claim = %d %q", code, reason)
	}
	if code, _ := rig.sandbox(t, rig.start(t, id)).claim(t, "openhands", ""); code != http.StatusOK {
		t.Errorf("starting it again claims %d", code)
	}
}

func (r *computerRig) goSilent(t *testing.T, id int64) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{`UPDATE agent_runs SET expires_at = now() - interval '1 minute' WHERE state = 'running'`, `UPDATE leases SET expires_at = now() - interval '1 minute'`} {
		if _, err := testPool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := testStore.ExpireLeases(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.ExpireRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.engine.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestAComputerThatGoesSilentLeavesTheRunToItsPersonHoweverOften(t *testing.T) {
	rig := newComputerRig(t)
	id := rig.admit(t, "req-silent")
	for silences := range store.MaxRunAttempts + 1 {
		started := rig.start(t, id)
		if code, _ := rig.sandbox(t, started).claim(t, "openhands", ""); code != http.StatusOK {
			t.Fatalf("claim after %d silences = %d", silences, code)
		}
		rig.goSilent(t, id)
		if wait := rig.waiting(t, id); wait == nil || wait.RunsOn == nil || wait.RunID == started.Run.ID {
			t.Fatalf("waitingForClient after %d silences = %+v, want a new Run on alice's computer", silences+1, wait)
		}
	}
}

func TestAFailureOfTheAgentOnAPersonsComputerCountsAsOnTheCluster(t *testing.T) {
	rig := newComputerRig(t)
	id := rig.admit(t, "req-failing")
	for attempt := range store.MaxRunAttempts {
		if code, _ := rig.sandbox(t, rig.start(t, id)).claim(t, "openhands", ""); code != http.StatusOK {
			t.Fatalf("claim %d = %d", attempt+1, code)
		}
		if _, err := testPool.Exec(context.Background(), `UPDATE agent_runs SET state = 'finished', finished_at = now(), outcome = 'failed',
			failure_reason = 'agent_error' WHERE work_item_id = $1 AND state = 'running'`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := testPool.Exec(context.Background(), `DELETE FROM leases WHERE work_item_id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if err := rig.engine.EvaluateItem(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	if wait := rig.waiting(t, id); wait != nil {
		t.Fatalf("waitingForClient after %d failures of the agent = %+v, want a closed Shift", store.MaxRunAttempts, wait)
	}
}

func TestAPersonGivesAWaitingRunToTheCluster(t *testing.T) {
	rig := newComputerRig(t)
	id := rig.admit(t, "req-move")
	started := rig.start(t, id)
	rig.post(t, "alice", id, "computer-run/to-cluster", http.StatusOK)
	if wait := rig.waiting(t, id); wait != nil {
		t.Errorf("the Work Item still waits for a person: %+v", wait)
	}
	if n, err := testStore.PendingRunsFor(context.Background(), "bronze", "builder", "openhands"); err != nil || n != 1 {
		t.Errorf("PendingRunsFor = %d, %v; the scaler must start a pod", n, err)
	}
	var choices string
	if err := testPool.QueryRow(context.Background(), `SELECT COALESCE(role_choices::text, '') FROM work_items WHERE id = $1`, id).Scan(&choices); err != nil || strings.Contains(choices, work.RunsOnOwnComputer) {
		t.Errorf("choices = %s, %v; later Rounds must stay on the cluster", choices, err)
	}
	box := rig.sandbox(t, started)
	if code, _, reason := box.call(t, box.ploegd, http.MethodPost, "/api/v1/claim", `{"team":"bronze","role":"builder","harness":"openhands"}`); code != http.StatusForbidden || reason != gatewaycontract.RefusedTicket {
		t.Errorf("the old ticket = %d %q", code, reason)
	}
	rig.refused(t, "alice", id, "computer-run", http.StatusConflict, "no_computer_run")
}

func TestARunOnAPersonsComputerTakesAPlaceOfTheTeam(t *testing.T) {
	rig := newComputerRig(t)
	rig.server.TeamCaps = config.RunCaps{"bronze": 1}
	first, second := rig.admit(t, "req-1"), rig.admit(t, "req-2")
	waiting := rig.sandbox(t, rig.start(t, second))
	if code, _ := rig.sandbox(t, rig.start(t, first)).claim(t, "openhands", ""); code != http.StatusOK {
		t.Fatalf("the first claims %d", code)
	}
	rig.refused(t, "alice", second, "computer-run", http.StatusConflict, "team_full")
	if code, _ := waiting.claim(t, "openhands", ""); code != http.StatusNoContent {
		t.Errorf("a full Team's second Run claims %d", code)
	}
}

func TestATicketIsWorthNothingToAnotherTeamsGateway(t *testing.T) {
	rig := newComputerRig(t)
	started := rig.start(t, rig.admit(t, "req-gateway"))
	ask := func(token, body string) int {
		r := httptest.NewRequest(http.MethodPost, gatewaycontract.ComputersPath, strings.NewReader(body))
		r.Header.Set(gatewaycontract.AuthorizationHeader, "Bearer "+token)
		w := httptest.NewRecorder()
		rig.server.Handler().ServeHTTP(w, r)
		return w.Code
	}
	ticket := `{"ticket":"` + started.Session.Ticket + `"}`
	for name, tc := range map[string]struct {
		token, body string
		want        int
	}{
		"its own gateway":        {runsGatewayToken, ticket, http.StatusOK},
		"another Team's gateway": {otherGatewayToken, ticket, http.StatusForbidden},
		"no gateway":             {"nobody", ticket, http.StatusUnauthorized},
		"another ticket":         {runsGatewayToken, `{"ticket":"` + strings.Repeat("0", 64) + `"}`, http.StatusForbidden},
		"no ticket":              {runsGatewayToken, `{}`, http.StatusBadRequest},
	} {
		if got := ask(tc.token, tc.body); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

func TestReadComputerPods(t *testing.T) {
	gated := func(team string) bool { return team == "bronze" }
	entry := `{"team":"bronze","role":"builder","harness":"openhands","pod":{"spec":{}}}`
	for name, tc := range map[string]struct{ raw, want string }{
		"one":                              {"[" + entry + "]", ""},
		"none":                             {"[]", ""},
		"twice":                            {"[" + entry + "," + entry + "]", "twice"},
		"no pod":                           {`[{"team":"bronze","role":"builder","harness":"openhands"}]`, "a pod"},
		"a Team without a gateway":         {strings.Replace("["+entry+"]", "bronze", "silver", 1), "no credential gateway"},
		"something that is not JSON":       {"teams: []", "PLOEG_OWN_COMPUTER_PODS_FILE"},
		"a pod that is not a pod but text": {`[{"team":"bronze","role":"builder","harness":"openhands","pod":"x"}]`, "a pod"},
	} {
		file := filepath.Join(t.TempDir(), "pods.json")
		if err := os.WriteFile(file, []byte(tc.raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadComputerPods(file, gated); (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if pods, err := ReadComputerPods("", gated); err != nil || pods != nil {
		t.Errorf("no file = %v, %v", pods, err)
	}
	if _, err := ReadComputerPods(filepath.Join(t.TempDir(), "missing"), gated); err == nil {
		t.Error("a file that is not there offers nothing without a word")
	}
}
