package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/claudesession"
	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
)

type gatedClientRig struct {
	*routineRig
	broker *countingBroker
	claim  clientClaimResponse
	item   int64
}

func newGatedClientRig(t *testing.T, externalID string) *gatedClientRig {
	t.Helper()
	rig, broker := sessionGatewayRig(t)
	rig.server.OperatorConfig.TeamHarnesses = clientCarriedHarnesses()
	rig.server.WorkerSecurity = &WorkerSecurity{signingKey: []byte(strings.Repeat("s", 32))}
	rig.handler = rig.server.Handler()
	if _, gated := rig.server.CredentialGateways.bindingForTeam("bronze"); !gated {
		t.Fatal("the rig binds bronze to no gateway, so this proves nothing")
	}
	g := &gatedClientRig{routineRig: rig, broker: broker, item: rig.work(externalID)}
	r := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/operator/work-items/%d/claim", g.item), nil)
	r.Header.Set("Authorization", "Bearer "+rig.person())
	w := httptest.NewRecorder()
	rig.handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &g.claim) != nil || g.claim.Credential.ControlToken == "" {
		t.Fatalf("client claim for a gateway Team = %d %s, want the Run claimed", w.Code, w.Body)
	}
	return g
}

func (g *gatedClientRig) runCall(method, route, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/v1/runs/"+g.claim.Credential.RunToken+"/"+route, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+g.claim.Credential.ControlToken)
	r.Header.Set("X-Ploeg-Worker-ID", g.claim.Credential.WorkerID)
	w := httptest.NewRecorder()
	g.handler.ServeHTTP(w, r)
	return w
}

func (g *gatedClientRig) record(session claudesession.Claims) {
	g.t.Helper()
	body := fmt.Sprintf(`{"environmentId":%q,"sessionId":"session_%s","baseBranch":"development","title":"Add a health check","reference":"VIK-1"}`,
		session.EnvironmentID, session.SessionID)
	if w := g.runCall(http.MethodPost, "claude-session", body); w.Code != http.StatusNoContent {
		g.t.Fatalf("recording the dispatched session = %d %s, want 204", w.Code, w.Body)
	}
}

func clientSession(id, creator string) claudesession.Claims {
	return claudesession.Claims{EnvironmentID: clientEnvironment, SessionID: id, Creator: creator, ExpiresAt: time.Now().Add(time.Hour)}
}

func TestAClientCarriedSessionOfAGatewayTeamReachesTheForgeOnlyThroughItsGateway(t *testing.T) {
	g := newGatedClientRig(t, "2301")
	session := clientSession("01CLIENT00000001", "user:owner")

	if early := g.askSessionGrant(runsGatewayToken, session, "uid-runner", runnerPodIP); early.Code != http.StatusNotFound ||
		!strings.Contains(early.Body.String(), gatewaycontract.RefusedSessionNone) {
		t.Fatalf("a grant before the client recorded its session = %d %s, want 404 so the runner retries", early.Code, early.Body)
	}
	g.record(session)

	for name, tc := range map[string]struct {
		token  string
		claims claudesession.Claims
		want   int
	}{
		"no gateway token":          {"", session, http.StatusUnauthorized},
		"the gateway of another ns": {otherGatewayToken, session, http.StatusForbidden},
		"another session":           {runsGatewayToken, clientSession("01CLIENT00000002", "user:owner"), http.StatusNotFound},
		"a session no person made":  {runsGatewayToken, clientSession("01CLIENT00000001", "service:bot"), http.StatusForbidden},
	} {
		if got := g.askSessionGrant(tc.token, tc.claims, "uid-other", "10.4.0.8"); got.Code != tc.want || strings.Contains(got.Body.String(), "secret-tok-") {
			t.Errorf("%s: session grant = %d %s, want %d and no credential", name, got.Code, got.Body, tc.want)
		}
	}
	if g.broker.minted != 0 {
		t.Fatalf("refused asks minted %d credentials", g.broker.minted)
	}

	w := g.askSessionGrant(runsGatewayToken, session, "uid-runner", runnerPodIP)
	var grant gatewaycontract.Grant
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &grant) != nil {
		t.Fatalf("session grant = %d %s", w.Code, w.Body)
	}
	if grant.ForgeToken == "" || grant.Branch != "agent/vik-2301" || grant.Owner != "webgrip" || grant.Repo != "fixture" || !grant.Writes ||
		grant.ClaudeSession != session.SessionID || grant.Pin.PodUID != "uid-runner" || grant.ModelKey != "" {
		t.Fatalf("grant %+v", grant)
	}
	if other := g.askSessionGrant(runsGatewayToken, session, "uid-other", "10.4.0.8"); other.Code != http.StatusForbidden {
		t.Fatalf("another runner pod = %d %s, want 403", other.Code, other.Body)
	}

	direct := g.sessionCall("/api/v1/claude-sessions/forge-credential", session, "")
	if direct.Code != http.StatusForbidden || !strings.Contains(direct.Body.String(), "credential_gateway_mode") || g.broker.minted != 1 {
		t.Fatalf("push credential outside the gateway = %d %s after %d mints, want 403 credential_gateway_mode", direct.Code, direct.Body, g.broker.minted)
	}

	if _, err := testPool.Exec(context.Background(), `UPDATE agent_runs SET state = 'finished', finished_at = now() WHERE work_item_id = $1`, g.item); err != nil {
		t.Fatal(err)
	}
	if got := g.askSessionGrant(runsGatewayToken, session, "uid-runner", runnerPodIP); got.Code != http.StatusGone {
		t.Fatalf("a settled Run's session grant = %d %s, want 410", got.Code, got.Body)
	}
}

func TestAClientsCredentialForAGatewayTeamsRunOnlyRecordsItsSession(t *testing.T) {
	g := newGatedClientRig(t, "2302")
	g.record(clientSession("01CLIENT00000003", "user:owner"))
	for _, call := range []struct{ method, route string }{
		{http.MethodPost, "forge-credential"}, {http.MethodPost, "llm/credential"}, {http.MethodPost, "identity"},
		{http.MethodPost, "heartbeat"}, {http.MethodPost, "outcome"}, {http.MethodGet, "claude-session"},
	} {
		if w := g.runCall(call.method, call.route, `{}`); w.Code != http.StatusForbidden || w.Header().Get(gatewaycontract.RefusalHeader) != gatewaycontract.RefusedPin {
			t.Errorf("%s %s with the client's credential = %d %s, want 403 %s", call.method, call.route, w.Code, w.Body, gatewaycontract.RefusedPin)
		}
	}
}
