package credentialgateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
)

const computerSession = "0123456789abcdef0123456789abcdef"

var (
	liveTicket  = strings.Repeat("a1", 32)
	guessTicket = strings.Repeat("b2", 32)
)

type computerFixture struct {
	*fixture
	computers *httptest.Server
}

func newComputerFixture(t *testing.T, limits Limits) computerFixture {
	t.Helper()
	f := computerFixture{fixture: newFixture(t, limits)}
	f.pods.set()
	f.tickets = map[string]gatewaycontract.Computer{liveTicket: {SessionID: computerSession, Team: "builders", Role: "writer"}}
	f.pinnedTo = computerSession
	f.computers = httptest.NewServer(f.gateway.ComputerHandler())
	t.Cleanup(f.computers.Close)
	return f
}

func (f computerFixture) send(t *testing.T, method, path, ticket, authorization, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, f.computers.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set(workerIDHeader, computerSession)
	if ticket != "" {
		req.Header.Set(gatewaycontract.TicketHeader, ticket)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

func TestAPodOnAPersonsComputerReachesWhatAPodOfTheClusterReaches(t *testing.T) {
	f := newComputerFixture(t, Limits{})
	if resp := f.send(t, http.MethodPost, "/ploegd"+claimPath, liveTicket, "", `{"team":"builders","role":"writer"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("claim: %d %s", resp.StatusCode, resp.Header.Get(gatewaycontract.RefusalHeader))
	}
	claim := f.ploegd.last()
	pod := gatewaycontract.OwnComputerPod(computerSession)
	for header, want := range map[string]string{"Authorization": "Bearer " + bootstrapToken, gatewaycontract.PodNameHeader: pod,
		gatewaycontract.PodUIDHeader: computerSession, gatewaycontract.PodIPHeader: pod, gatewaycontract.TicketHeader: ""} {
		if got := claim.Header.Get(header); got != want {
			t.Errorf("ploegd got %s %q on the claim, want %q", header, got, want)
		}
	}
	if claim.URL.Path != claimPath {
		t.Errorf("the claim reached ploegd at %s", claim.URL.Path)
	}
	if resp := f.send(t, http.MethodPost, "/ploegd/api/v1/runs/run-1/heartbeat", liveTicket, "Bearer "+runCapability, "{}"); resp.StatusCode != http.StatusOK {
		t.Errorf("heartbeat: %d %s", resp.StatusCode, resp.Header.Get(gatewaycontract.RefusalHeader))
	}
	if resp := f.send(t, http.MethodGet, "/forge/api/v1/repos/acme/widgets/pulls", liveTicket, "token "+runCapability, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("forge: %d %s", resp.StatusCode, resp.Header.Get(gatewaycontract.RefusalHeader))
	}
	if r := f.forge.last(); r.Header.Get("Authorization") != "token "+realForgeToken || r.URL.Path != "/api/v1/repos/acme/widgets/pulls" || r.Header.Get(gatewaycontract.TicketHeader) != "" {
		t.Errorf("the forge got %s with %v", r.URL.Path, r.Header)
	}
	if resp := f.send(t, http.MethodPost, "/model/v1/chat/completions", liveTicket, "Bearer "+runCapability, "{}"); resp.StatusCode != http.StatusOK {
		t.Fatalf("model: %d %s", resp.StatusCode, resp.Header.Get(gatewaycontract.RefusalHeader))
	}
	if r := f.model.last(); r.Header.Get("Authorization") != "Bearer "+realModelKey || r.Header.Get(gatewaycontract.TicketHeader) != "" {
		t.Errorf("the model gateway got %v", r.Header)
	}
	if f.asked != 1 {
		t.Errorf("the gateway asked ploegd %d times for one ticket", f.asked)
	}
}

func TestAPodOnAPersonsComputerIsRefusedWhatAPodOfTheClusterIs(t *testing.T) {
	cases := map[string]struct {
		method, path, ticket, authorization, body string
		prepare                                   func(computerFixture)
		status                                    int
		reason                                    string
	}{
		"no ticket":              {http.MethodGet, "/forge/api/v1/repos/acme/widgets/pulls", "", "token " + runCapability, "", nil, 403, gatewaycontract.RefusedTicket},
		"a malformed ticket":     {http.MethodGet, "/forge/api/v1/repos/acme/widgets/pulls", "x", "token " + runCapability, "", nil, 403, gatewaycontract.RefusedTicket},
		"a guessed ticket":       {http.MethodGet, "/forge/api/v1/repos/acme/widgets/pulls", guessTicket, "token " + runCapability, "", nil, 403, gatewaycontract.RefusedTicket},
		"no capability":          {http.MethodGet, "/forge/api/v1/repos/acme/widgets/pulls", liveTicket, "", "", nil, 403, gatewaycontract.RefusedNoCapability},
		"another Run":            {http.MethodGet, "/forge/api/v1/repos/acme/widgets/pulls", liveTicket, "token " + otherCapability, "", nil, 403, gatewaycontract.RefusedCapability},
		"another repository":     {http.MethodGet, "/forge/api/v1/repos/acme/secrets/pulls", liveTicket, "token " + runCapability, "", nil, 403, "outside_repository"},
		"a merge":                {http.MethodPost, "/forge/api/v1/repos/acme/widgets/pulls/3/merge", liveTicket, "token " + runCapability, "", nil, 403, "forbidden_endpoint"},
		"a model key":            {http.MethodPost, "/model/key/generate", liveTicket, "Bearer " + runCapability, "{}", nil, 403, gatewaycontract.RefusedRoute},
		"ploegd's operator API":  {http.MethodGet, "/ploegd/api/v1/operator/work-items", liveTicket, "Bearer " + runCapability, "", nil, 403, gatewaycontract.RefusedRoute},
		"the gateway's own API":  {http.MethodPost, "/ploegd" + gatewaycontract.GrantsPath, liveTicket, "Bearer " + runCapability, "{}", nil, 403, gatewaycontract.RefusedRoute},
		"another Team's claim":   {http.MethodPost, "/ploegd" + claimPath, liveTicket, "", `{"team":"others","role":"writer"}`, nil, 403, gatewaycontract.RefusedClaim},
		"another Role's claim":   {http.MethodPost, "/ploegd" + claimPath, liveTicket, "", `{"team":"builders","role":"reviewer"}`, nil, 403, gatewaycontract.RefusedClaim},
		"no route family":        {http.MethodGet, "/session/x", liveTicket, "Bearer " + runCapability, "", nil, 403, gatewaycontract.RefusedRoute},
		"an unreachable ploegd":  {http.MethodGet, "/forge/api/v1/repos/acme/widgets/pulls", liveTicket, "token " + runCapability, "", func(f computerFixture) { f.down = true }, 503, gatewaycontract.RefusedUnavailable},
		"a Run of the cluster's": {http.MethodGet, "/forge/api/v1/repos/acme/widgets/pulls", liveTicket, "token " + runCapability, "", func(f computerFixture) { f.pinnedTo = "" }, 403, gatewaycontract.RefusedPin},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newComputerFixture(t, Limits{})
			if tc.prepare != nil {
				tc.prepare(f)
			}
			resp := f.send(t, tc.method, tc.path, tc.ticket, tc.authorization, tc.body)
			if resp.StatusCode != tc.status || resp.Header.Get(gatewaycontract.RefusalHeader) != tc.reason {
				t.Fatalf("status %d reason %q, want %d %q", resp.StatusCode, resp.Header.Get(gatewaycontract.RefusalHeader), tc.status, tc.reason)
			}
			if f.forge.count()+f.model.count()+f.ploegd.count() != 0 {
				t.Fatal("a refused request reached an upstream")
			}
		})
	}
}

func TestAComputersCapabilityIsWorthNothingOnTheClustersListeners(t *testing.T) {
	f := newComputerFixture(t, Limits{})
	resp := do(t, http.MethodGet, f.forgeGW.URL+"/api/v1/repos/acme/widgets/pulls", nil,
		map[string]string{"Authorization": "token " + runCapability, gatewaycontract.TicketHeader: liveTicket})
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(gatewaycontract.RefusalHeader) != gatewaycontract.RefusedPin {
		t.Fatalf("status %d reason %q", resp.StatusCode, resp.Header.Get(gatewaycontract.RefusalHeader))
	}
}

func TestGuessingTicketsStopsAtTheGatewayAndLeavesKnownOnesAlone(t *testing.T) {
	f := newComputerFixture(t, Limits{Ploegd: FamilyLimit{RequestsPerSecond: 0.001, Burst: 3}})
	path := "/forge/api/v1/repos/acme/widgets/pulls"
	if resp := f.send(t, http.MethodGet, path, liveTicket, "token "+runCapability, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("the live ticket: %d", resp.StatusCode)
	}
	last := 0
	for range 5 {
		last = f.send(t, http.MethodGet, path, guessTicket, "token "+runCapability, "").StatusCode
	}
	if last != http.StatusTooManyRequests || f.asked != 3 {
		t.Errorf("after five guesses the gateway answers %d and asked ploegd %d times, want 429 and 3", last, f.asked)
	}
	f.gateway.computers.entries[liveTicket] = cachedComputer{pod: f.gateway.computers.entries[liveTicket].pod}
	if resp := f.send(t, http.MethodGet, path, liveTicket, "token "+runCapability, ""); resp.StatusCode != http.StatusOK {
		t.Errorf("the live ticket while others are guessed: %d", resp.StatusCode)
	}
}
