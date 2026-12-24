package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/forgebroker"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type mintingBroker struct{ forgebroker.Static }

func (mintingBroker) Mint(context.Context, forgebroker.MintRequest) (forgebroker.Credential, error) {
	return forgebroker.Credential{ID: "42", Token: "minted-for-this-run"}, nil
}

func targetedWriterShift(t *testing.T, externalID string) {
	t.Helper()
	ctx := context.Background()
	id, _, err := testStore.IngestAssigned(ctx, work.WorkItem{
		Provider: "vikunja", ExternalID: externalID, Team: "bronze", Title: "t",
		Target: &work.Target{Owner: "webgrip", Repo: "fixture"},
	})
	if err != nil {
		t.Fatalf("IngestAssigned: %v", err)
	}
	shiftID, err := testStore.OpenShift(ctx, id, "bronze", "agent/vik-"+externalID, 10)
	if err != nil {
		t.Fatalf("OpenShift: %v", err)
	}
	if _, err := testStore.OpenRound(ctx, shiftID, 0, []store.Role{{Name: "builder", Writes: true, Cap: 1}}); err != nil {
		t.Fatalf("OpenRound: %v", err)
	}
}

func forgeClaimServer(creds forgebroker.Broker) http.Handler {
	return forgeClaimServerWith(creds, false)
}

func forgeClaimServerWith(creds forgebroker.Broker, sharedForgeToken bool) http.Handler {
	return (&Server{
		Store:            testStore,
		LeaseTTL:         time.Minute,
		Log:              slog.New(slog.DiscardHandler),
		ForgeCreds:       creds,
		SharedForgeToken: sharedForgeToken,
		WorkerSecurity:   &WorkerSecurity{AllowLegacy: true},
	}).Handler()
}

const (
	builderClaim  = `{"team":"bronze","role":"builder","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`
	planlessClaim = `{"team":"bronze","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`
)

func planlessWork(t *testing.T, externalID string, target *work.Target) {
	t.Helper()
	if _, _, err := testStore.IngestAssigned(context.Background(), work.WorkItem{
		Provider: "vikunja", ExternalID: externalID, Team: "bronze", Title: "t", Target: target,
	}); err != nil {
		t.Fatal(err)
	}
}

func untargetedWriterShift(t *testing.T, externalID string) {
	t.Helper()
	shiftFixture(t, externalID, 10, []store.Role{{Name: "builder", Writes: true, Cap: 1}})
}

func TestClaim_AWritingRunWithoutACredentialOfItsOwnIsNotHandedOut(t *testing.T) {
	registered := &work.Target{Owner: "webgrip", Repo: "fixture"}
	shared := forgebroker.Static{Token: "the-shared-org-wide-pat"}
	cases := []struct {
		name   string
		creds  forgebroker.Broker
		work   func(t *testing.T)
		claim  string
		reason string
	}{
		{"no repository, on a forge that mints", mintingBroker{}, func(t *testing.T) { untargetedWriterShift(t, "3130") }, builderClaim, "this Work Item names none"},
		{"no repository and no Shift plan, on a forge that mints", mintingBroker{}, func(t *testing.T) { planlessWork(t, "3131", nil) }, planlessClaim, "this Work Item names none"},
		{"a forge that cannot mint", shared, func(t *testing.T) { targetedWriterShift(t, "3132") }, builderClaim, "cannot mint a push credential"},
		{"a forge that cannot mint and no Shift plan", shared, func(t *testing.T) { planlessWork(t, "3133", registered) }, planlessClaim, "cannot mint a push credential"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reset(t)
			tc.work(t)
			if code, _ := postClaim(t, forgeClaimServer(tc.creds), tc.claim); code != http.StatusNoContent {
				t.Fatalf("claim returned %d, want 204", code)
			}
			var outcome, reason string
			if err := testPool.QueryRow(context.Background(),
				`SELECT outcome, stuck_reason FROM agent_runs WHERE state = 'finished'`).Scan(&outcome, &reason); err != nil {
				t.Fatalf("read the refused Run: %v", err)
			}
			if outcome != string(work.OutcomeStuck) || !strings.Contains(reason, tc.reason) || !strings.Contains(reason, "PLOEG_SHARED_FORGE_TOKEN") {
				t.Errorf("refused Run = %s %q, want stuck with %q and the setting that allows it", outcome, reason, tc.reason)
			}
			if n := auditedSharedForgeTokens(t); n != 0 {
				t.Errorf("%d audit rows say a refused Run pushes with the shared token", n)
			}
		})
	}
}

func TestClaim_AWritingRunMayUseTheSharedForgeTokenOnlyWhereItIsAllowed(t *testing.T) {
	cases := []struct {
		name  string
		creds forgebroker.Broker
		work  func(t *testing.T)
		claim string
	}{
		{"no repository, on a forge that mints", mintingBroker{}, func(t *testing.T) { untargetedWriterShift(t, "3134") }, builderClaim},
		{"a forge that cannot mint and no Shift plan", forgebroker.Static{Token: "the-shared-org-wide-pat"}, func(t *testing.T) { planlessWork(t, "3135", nil) }, planlessClaim},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reset(t)
			tc.work(t)
			code, resp := postClaim(t, forgeClaimServerWith(tc.creds, true), tc.claim)
			if code != http.StatusOK {
				t.Fatalf("claim returned %d, want 200", code)
			}
			if resp.ForgeToken != "" || resp.ForgeTokenPerRun {
				t.Errorf("the claim carried forge token %q (per-run %v)", resp.ForgeToken, resp.ForgeTokenPerRun)
			}
			if n := auditedSharedForgeTokens(t); n != 1 {
				t.Errorf("%d audit rows say the Run pushes with the shared token, want 1", n)
			}
		})
	}
}

func TestClaim_AReadingRunKeepsItsReadOnlyToken(t *testing.T) {
	reset(t)
	shiftFixture(t, "3136", 10, []store.Role{{Name: "builder", Cap: 1}})
	if code, _ := postClaim(t, forgeClaimServer(forgebroker.Static{Token: "the-shared-org-wide-pat"}), builderClaim); code != http.StatusOK {
		t.Fatalf("claim returned %d, want 200: a reader pushes with nothing", code)
	}
	if n := auditedSharedForgeTokens(t); n != 0 {
		t.Errorf("%d audit rows say a reading Run pushes with the shared token", n)
	}
}

func auditedSharedForgeTokens(t *testing.T) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_log WHERE action = $1 AND work_item_id IS NOT NULL`, store.ActionSharedForgeToken).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestClaim_NeverReturnsTheSharedForgeToken(t *testing.T) {
	reset(t)
	targetedWriterShift(t, "990")
	h := forgeClaimServerWith(forgebroker.Static{Token: "the-shared-org-wide-pat"}, true)

	code, resp := postClaim(t, h, `{"team":"bronze","role":"builder","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	if code != http.StatusOK {
		t.Fatalf("claim returned %d, want 200", code)
	}
	if resp.ForgeToken != "" || resp.ForgeTokenPerRun {
		t.Errorf("claim carried forge token %q (per-run %v); the shared token must stay in the worker's environment", resp.ForgeToken, resp.ForgeTokenPerRun)
	}
}

func TestClaim_ReturnsAMintedForgeToken(t *testing.T) {
	reset(t)
	targetedWriterShift(t, "991")
	h := forgeClaimServer(mintingBroker{})

	code, resp := postClaim(t, h, `{"team":"bronze","role":"builder","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	if code != http.StatusOK {
		t.Fatalf("claim returned %d, want 200", code)
	}
	if resp.ForgeToken != "minted-for-this-run" || !resp.ForgeTokenPerRun {
		t.Errorf("claim carried forge token %q (per-run %v), want the minted per-run token", resp.ForgeToken, resp.ForgeTokenPerRun)
	}
}

type failingMintBroker struct{ forgebroker.Static }

func (failingMintBroker) Mint(context.Context, forgebroker.MintRequest) (forgebroker.Credential, error) {
	return forgebroker.Credential{}, errors.New("forgejo token API: HTTP 401")
}

func TestClaim_AFailedMintEndsTheRunAsAnInfraNodeFailure(t *testing.T) {
	reset(t)
	targetedWriterShift(t, "992")
	h := forgeClaimServer(failingMintBroker{})

	code, _ := postClaim(t, h, `{"team":"bronze","role":"builder","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	if code != http.StatusNoContent {
		t.Fatalf("claim returned %d, want 204: nothing may run without its push credential", code)
	}
	var outcome, reason string
	if err := testPool.QueryRow(context.Background(),
		`SELECT outcome, failure_reason FROM agent_runs WHERE state = 'finished'`).Scan(&outcome, &reason); err != nil {
		t.Fatalf("read the released Run: %v", err)
	}
	if outcome != string(work.OutcomeFailed) || reason != string(work.FailureInfraNode) {
		t.Errorf("released Run = %s/%s, want failed/infra_node", outcome, reason)
	}
}
