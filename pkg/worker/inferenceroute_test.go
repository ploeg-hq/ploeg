package worker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type modelRequest struct{ method, path string }

func sendWithPlaceholder(t *testing.T, p *llmKeyProxy, request modelRequest) *http.Response {
	t.Helper()
	host, _, _ := strings.Cut(strings.TrimPrefix(p.baseURL, "http://"), "/")
	req, err := http.NewRequest(request.method, "http://"+host+request.path, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+p.placeholder)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func countingGateway(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	forwarded := &atomic.Int32{}
	gw := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwarded.Add(1) }))
	t.Cleanup(gw.Close)
	return gw.URL, forwarded
}

func TestKeyProxyForwardsInferenceRoutesOnly(t *testing.T) {
	inference := []modelRequest{
		{http.MethodPost, "/chat/completions"},
		{http.MethodPost, "/v1/chat/completions"},
		{http.MethodPost, "/v1/completions"},
		{http.MethodPost, "/v1/embeddings"},
		{http.MethodPost, "/v1/responses"},
		{http.MethodPost, "/v1/messages?beta=true"},
		{http.MethodPost, "/v1/messages/count_tokens"},
		{http.MethodGet, "/v1/models"},
		{http.MethodGet, "/model/info"},
		{http.MethodPost, "/mcp"},
		{http.MethodPost, "/mcp/"},
		{http.MethodGet, "/mcp/tools/list"},
	}
	other := []modelRequest{
		{http.MethodGet, "/"},
		{http.MethodPost, "/key/generate"},
		{http.MethodGet, "/v1/key/info"},
		{http.MethodGet, "/spend/logs"},
		{http.MethodPost, "/v1/files"},
		{http.MethodPost, "/v1/batches"},
		{http.MethodPost, "/anthropic/v1/messages"},
		{http.MethodPost, "/v1/mcp/server"},
		{http.MethodGet, "/v1/chat/completions"},
		{http.MethodPost, "/v1/chat/completions/"},
		{http.MethodDelete, "/v1/models"},
		{http.MethodPost, "/v1/chat/completions/../../key/generate"},
		{http.MethodPost, "/v1/%6bey/generate"},
		{http.MethodPost, "/mcp/../key/generate"},
		{http.MethodPost, "/mcp//key/generate"},
	}
	for _, root := range []string{"", "/litellm"} {
		for _, base := range []string{root, root + "/v1", root + "/v1/"} {
			t.Run("gateway at "+base, func(t *testing.T) {
				gateway, forwarded := countingGateway(t)
				logs, log := newCapturedLog()
				p, err := startLLMKeyProxy(gateway+base, leakTestModelKey, nil, proxyRun{trace: refusalTestRun, log: log})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(p.close)

				for _, r := range other {
					resp := sendWithPlaceholder(t, p, modelRequest{r.method, root + r.path})
					if resp.StatusCode != http.StatusForbidden || resp.Header.Get(RefusalHeader) != string(refusalForbiddenRoute) {
						t.Errorf("%s %s: %d %q, want a refusal", r.method, r.path, resp.StatusCode, resp.Header.Get(RefusalHeader))
					}
				}
				if n := forwarded.Load(); n != 0 {
					t.Errorf("%d requests outside inference reached the gateway", n)
				}
				if n := len(logs.refusals(t)); n != len(other) {
					t.Errorf("%d refusal lines, want %d:\n%s", n, len(other), logs.text())
				}

				for _, r := range inference {
					if resp := sendWithPlaceholder(t, p, modelRequest{r.method, root + r.path}); resp.StatusCode != http.StatusOK {
						t.Errorf("%s %s: %d, want it forwarded", r.method, r.path, resp.StatusCode)
					}
				}
				if n := int(forwarded.Load()); n != len(inference) {
					t.Errorf("%d inference requests reached the gateway, want %d", n, len(inference))
				}
			})
		}
	}
}

func TestKeyProxyRefusesAPathOutsideTheGatewaysOwn(t *testing.T) {
	gateway, forwarded := countingGateway(t)
	p, err := startLLMKeyProxy(gateway+"/litellm/v1", leakTestModelKey, nil, proxyRun{log: discardLog()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	for _, path := range []string{"/v1/chat/completions", "/litellm-admin/v1/chat/completions"} {
		if resp := sendWithPlaceholder(t, p, modelRequest{http.MethodPost, path}); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", path, resp.StatusCode)
		}
	}
	if n := forwarded.Load(); n != 0 {
		t.Fatalf("%d requests reached another path of the gateway's host", n)
	}
}
