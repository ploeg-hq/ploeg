package credentialgateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
	"github.com/ploeg-hq/ploeg/pkg/kubeauth"
)

type silentKubernetes struct{}

func (silentKubernetes) PodsAt(context.Context, string, string, string) ([]kubeauth.Pod, error) {
	return nil, errors.New("dial tcp 10.0.0.1:443: i/o timeout")
}

// The worker takes 403 on a renewal as "this Run is not yours any more" and
// stops its agent. A gateway that has just started and cannot reach the
// Kubernetes API yet does not know that.
func TestARunIsNotRefusedWhileKubernetesGivesNoAnswer(t *testing.T) {
	f := newFixture(t, Limits{})
	f.gateway.pods.lookup = silentKubernetes{}
	for name, tc := range map[string]struct{ url, body string }{
		"renewal":    {f.control.URL + "/api/v1/runs/run-1/renew", ""},
		"model call": {f.modelGW.URL + "/v1/chat/completions", `{"model":"m"}`},
		"forge call": {f.forgeGW.URL + "/api/v1/repos/acme/widgets/pulls", "{}"},
	} {
		t.Run(name, func(t *testing.T) {
			resp := do(t, http.MethodPost, tc.url, strings.NewReader(tc.body), map[string]string{"Authorization": "Bearer " + runCapability, workerIDHeader: podName})
			if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get(gatewaycontract.RefusalHeader) != gatewaycontract.RefusedUnavailable {
				t.Fatalf("answered %d %q, want 503 %q", resp.StatusCode, resp.Header.Get(gatewaycontract.RefusalHeader), gatewaycontract.RefusedUnavailable)
			}
		})
	}
	if f.forge.count()+f.model.count()+f.ploegd.count() != 0 {
		t.Fatal("a request of an unidentified pod was forwarded")
	}
}
