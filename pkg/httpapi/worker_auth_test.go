package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

type managedBrokerFixture struct {
	calls   int
	fail    bool
	request llmbroker.MintRequest
}

func (b *managedBrokerFixture) Mint(_ context.Context, r llmbroker.MintRequest) (llmbroker.Credential, error) {
	b.calls++
	b.request = r
	if b.fail {
		return llmbroker.Credential{}, errors.New("gateway lost response")
	}
	return llmbroker.Credential{APIKey: "fixture-inference", Alias: "ploeg-" + r.RunToken[:12], MCPAccessGroups: r.MCPAccessGroups}, nil
}
func (*managedBrokerFixture) Revoke(context.Context, llmbroker.Credential) error   { return nil }
func (*managedBrokerFixture) RevokeForRun(context.Context, string) error           { return nil }
func (*managedBrokerFixture) SpendForRun(context.Context, string) (float64, error) { return 0.3, nil }

func secureWorkerFixture(t *testing.T, b *managedBrokerFixture) (*Server, string) {
	t.Helper()
	reset(t)
	shiftFixture(t, "auth-fixture", 5, []store.Role{{Name: "reviewer", Cap: 1}})
	bootstrap := strings.Repeat("b", 32)
	registry, _ := json.Marshal([]WorkerBootstrap{{Token: bootstrap, Team: "bronze", Role: "reviewer"}})
	a, err := NewWorkerSecurity(string(registry), strings.Repeat("s", 32), false)
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewLLMControl(testStore, b, `[{"team":"bronze","role":"reviewer","budgetUsd":1,"models":["trusted-model"],"ttl":"1h"}]`)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{Log: slog.New(slog.DiscardHandler), Store: testStore, LeaseTTL: time.Minute, RoleCaps: plan.Plans{}, WorkerSecurity: a, LLMControl: c}, bootstrap
}

func workerRequest(s *Server, method, path, token, worker, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("X-Ploeg-Worker-ID", worker)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestWorkerControlRejectsWrongScopesAndExpiredLeases(t *testing.T) {
	s, bootstrap := secureWorkerFixture(t, &managedBrokerFixture{})
	s.Log = slog.New(slog.DiscardHandler)
	for _, token := range []string{"", strings.Repeat("x", 32)} {
		if got := workerRequest(s, "POST", "/api/v1/claim", token, "pod", "{\"harness\":\"openhands\",\"forgeTokenIsolation\":\"proxy\",\"llmKeyIsolation\":\"proxy\",\"team\":\"bronze\",\"role\":\"reviewer\"}").Code; got != 401 {
			t.Fatalf("unauthorized claim=%d", got)
		}
	}
	if got := workerRequest(s, "POST", "/api/v1/claim", bootstrap, "pod", `{"team":"other","role":"reviewer","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`).Code; got != 401 {
		t.Fatalf("wrong team=%d", got)
	}
	w := workerRequest(s, "POST", "/api/v1/claim", bootstrap, "pod", `{"team":"bronze","role":"reviewer","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	var claim struct {
		RunToken     string `json:"runToken"`
		ControlToken string `json:"controlToken"`
	}
	if w.Code != 200 || json.NewDecoder(w.Body).Decode(&claim) != nil || claim.ControlToken == "" {
		t.Fatalf("managed claim=%d %s", w.Code, w.Body.String())
	}
	path := "/api/v1/runs/" + claim.RunToken + "/renew"
	for _, tc := range []struct{ token, worker string }{{bootstrap, "pod"}, {claim.ControlToken, "other-pod"}, {claim.RunToken, "pod"}} {
		if got := workerRequest(s, "POST", path, tc.token, tc.worker, "").Code; got != 401 {
			t.Fatalf("wrong scope=%d", got)
		}
	}
	if got := workerRequest(s, "POST", path, claim.ControlToken, "pod", "").Code; got != 200 {
		t.Fatalf("renew=%d", got)
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE agent_runs SET expires_at=now()-interval '1 second' WHERE run_token=$1`, claim.RunToken); err != nil {
		t.Fatal(err)
	}
	if got := workerRequest(s, "POST", path, claim.ControlToken, "pod", "").Code; got != 401 {
		t.Fatalf("expired lease=%d", got)
	}
}

func TestManagedMintUsesControllerPolicyAndDoesNotRetryUnknownEffects(t *testing.T) {
	b := &managedBrokerFixture{fail: true}
	s, bootstrap := secureWorkerFixture(t, b)
	var logs bytes.Buffer
	s.Log = slog.New(slog.NewTextHandler(&logs, nil))
	w := workerRequest(s, "POST", "/api/v1/claim", bootstrap, "pod", `{"team":"bronze","role":"reviewer","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	var claim struct {
		RunToken     string `json:"runToken"`
		ControlToken string `json:"controlToken"`
	}
	if w.Code != 200 || json.NewDecoder(w.Body).Decode(&claim) != nil {
		t.Fatal("claim decode")
	}
	path := "/api/v1/runs/" + claim.RunToken + "/llm/credential"
	for i := 0; i < 2; i++ {
		if got := workerRequest(s, "POST", path, claim.ControlToken, "pod", `{"budgetUsd":999,"models":["untrusted"]}`).Code; got < 400 {
			t.Fatal("unknown mint was retried successfully")
		}
	}
	if b.calls != 1 || b.request.BudgetUSD != 1 || len(b.request.Models) != 1 || b.request.Models[0] != "trusted-model" {
		t.Fatalf("untrusted issuance policy or duplicate call: %+v", b.request)
	}
	a, err := testStore.LLMAccount(context.Background(), claim.RunToken)
	if err != nil || a.State != "unknown" {
		t.Fatalf("account=%+v %v", a, err)
	}
	logged := logs.String()
	if !strings.Contains(logged, "no model key issued for the run") || !strings.Contains(logged, "gateway lost response") || !strings.Contains(logged, a.Alias) {
		t.Errorf("ploegd's log does not say why the mint failed:\n%s", logged)
	}
	if strings.Contains(logged, claim.RunToken) || strings.Contains(logged, claim.ControlToken) {
		t.Error("ploegd's log holds the Run's token")
	}
}

func TestWorkerCapabilityBindsAudienceAndExpiry(t *testing.T) {
	a, err := NewWorkerSecurity(`[]`, strings.Repeat("fixture-signing", 3), false)
	if err != nil {
		t.Fatal(err)
	}
	valid := workerCapability{Audience: "ploeg-worker-run", RunToken: "fixture-run", WorkerID: "fixture-worker", Team: "fixture-team", Role: "reviewer", Expires: time.Now().Add(time.Minute).Unix()}
	if _, ok := a.verify(a.sign(valid)); !ok {
		t.Fatal("valid worker capability rejected")
	}
	for _, mutation := range []func(*workerCapability){
		func(c *workerCapability) { c.Audience = "operator" },
		func(c *workerCapability) { c.Expires = time.Now().Add(-time.Second).Unix() },
		func(c *workerCapability) { c.WorkerID = "" },
	} {
		c := valid
		mutation(&c)
		if _, ok := a.verify(a.sign(c)); ok {
			t.Fatal("invalid signed worker scope accepted")
		}
	}
	if _, ok := a.verify(a.sign(valid) + "tampered"); ok {
		t.Fatal("tampered signature accepted")
	}
	if _, err := NewWorkerSecurity(`[]`, strings.Repeat("fixture-signing", 3), true); err == nil {
		t.Fatal("managed authority accepted in legacy mode")
	}
}

func TestWorkerRejectionLimitIsSharedAcrossReplicas(t *testing.T) {
	reset(t)
	ctx := context.Background()
	dsn := fmt.Sprintf("postgresql://postgres:postgres@localhost:%d/postgres?sslmode=disable", testPort)
	otherStore, err := store.New(ctx, dsn, store.PoolConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer otherStore.Close()
	replica := func(st *store.Store) *Server {
		a, err := NewWorkerSecurity(`[]`, strings.Repeat("s", 32), false)
		if err != nil {
			t.Fatal(err)
		}
		a.limited.after = func(time.Duration, func()) {}
		return &Server{Log: slog.New(slog.DiscardHandler), Store: st, LeaseTTL: time.Minute, RoleCaps: plan.Plans{}, WorkerSecurity: a}
	}
	replicas := []*Server{replica(testStore), replica(otherStore)}
	for i := 0; i < workerRejectionLimit; i++ {
		if got := workerRequest(replicas[i%2], "POST", "/api/v1/claim", strings.Repeat("x", 32), "pod", "{}").Code; got != 401 {
			t.Fatalf("rejection %d answered %d before the shared limit", i+1, got)
		}
	}
	for i, s := range replicas {
		if got := workerRequest(s, "POST", "/api/v1/claim", strings.Repeat("x", 32), "pod", "{}").Code; got != 429 {
			t.Fatalf("replica %d answered %d after %d rejections across both replicas", i, got, workerRejectionLimit)
		}
	}
	var recorded int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action='worker.request_rejected'`).Scan(&recorded); err != nil || recorded != workerRejectionLimit {
		t.Fatalf("recorded %d rejections, want %d: %v", recorded, workerRejectionLimit, err)
	}
}
