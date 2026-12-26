package httpapi

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/kubeauth"
)

type silentReviewer struct{}

func (silentReviewer) Review(context.Context, string, string) (kubeauth.ReviewedToken, error) {
	return kubeauth.ReviewedToken{}, errors.New("dial tcp 10.0.0.1:443: i/o timeout")
}

// A worker takes 401 and 403 on a renewal as "this Run is not yours any more"
// and stops its agent, so ploegd may answer them only when it knows.
func TestARunIsNotRefusedWhileKubernetesOrTheDatabaseGivesNoAnswer(t *testing.T) {
	s, bootstrap, _ := gatewayFixture(t)
	claim, _ := claimThroughGateway(t, s, bootstrap, gatewayHeaders(runsGatewayToken))
	renew := func() int {
		return gatewayRunRequest(s, claim.RunToken, "renew", claim.ControlToken, gatewayHeaders(runsGatewayToken)).Code
	}
	if got := renew(); got != http.StatusOK {
		t.Fatalf("renew = %d, want 200", got)
	}

	answering := s.CredentialGateways.reviewer
	s.CredentialGateways.reviewer = silentReviewer{}
	clear(s.CredentialGateways.reviewed)
	if got := renew(); got != http.StatusServiceUnavailable {
		t.Errorf("renew while Kubernetes gives no answer = %d, want 503", got)
	}
	s.CredentialGateways.reviewer = answering
	if got := renew(); got != http.StatusOK {
		t.Errorf("renew once Kubernetes answers again = %d, want 200", got)
	}

	if _, err := testPool.Exec(context.Background(), `ALTER TABLE agent_runs RENAME TO agent_runs_away`); err != nil {
		t.Fatal(err)
	}
	got := renew()
	if _, err := testPool.Exec(context.Background(), `ALTER TABLE agent_runs_away RENAME TO agent_runs`); err != nil {
		t.Fatal(err)
	}
	if got != http.StatusServiceUnavailable {
		t.Errorf("renew while the database gives no answer = %d, want 503", got)
	}
	if got := renew(); got != http.StatusOK {
		t.Errorf("renew once the database answers again = %d, want 200", got)
	}
}

// A bootstrap token opens a claim and nothing after it, so an installation
// may replace every token, as adding a Team can do, while agents work.
func TestARunGoesOnWhenEveryBootstrapTokenIsReplaced(t *testing.T) {
	s, bootstrap, _ := gatewayFixture(t)
	claim, _ := claimThroughGateway(t, s, bootstrap, gatewayHeaders(runsGatewayToken))
	for i := range s.WorkerSecurity.bootstraps {
		s.WorkerSecurity.bootstraps[i].Token = "replaced-" + s.WorkerSecurity.bootstraps[i].Token
	}
	if _, ok := s.WorkerSecurity.bootstrap(bootstrap); ok {
		t.Fatal("the old token still opens a claim")
	}
	if got := gatewayRunRequest(s, claim.RunToken, "renew", claim.ControlToken, gatewayHeaders(runsGatewayToken)); got.Code != http.StatusOK {
		t.Fatalf("renew = %d %s", got.Code, got.Body.String())
	}
	if got := askGrant(s, runsGatewayToken, claim.ControlToken, "10.1.2.3"); got.Code != http.StatusOK {
		t.Fatalf("grant = %d %s", got.Code, got.Body.String())
	}
}
