package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/config"
	"github.com/ploeg-hq/ploeg/pkg/connection"
	"github.com/ploeg-hq/ploeg/pkg/forgebroker"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/secretstore/secretstoretest"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/trackerbinding"
	"github.com/ploeg-hq/ploeg/pkg/worktarget"
)

func connectedWithToken(t *testing.T, port, kind string, instance connection.Instance, token string) (*connection.Service, string) {
	t.Helper()
	ctx := context.Background()
	for _, table := range []string{"work_targets", "connections", "connection_flows"} {
		if _, err := testPool.Exec(ctx, "DELETE FROM "+table); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &connection.Config{Enabled: true,
		Allow:     []connection.Allow{{Port: port, Kind: kind, Instance: kind, Methods: []string{"token"}}},
		Instances: map[string]connection.Instance{kind: instance}}
	instances, err := cfg.Resolve(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	svc := &connection.Service{Store: testStore, Secrets: secretstoretest.NewFake(), Config: cfg, Instances: instances, Connectors: connectors()}
	caller := connection.Caller{Consumer: "workbench", Person: "person-1", Via: "test"}
	started, refused := svc.Start(ctx, caller, connection.StartRequest{Port: port, Kind: kind, Instance: kind, Method: "token", Label: kind})
	if refused != nil {
		t.Fatalf("start: %+v", refused)
	}
	done, refused := svc.Complete(ctx, caller, connection.CompleteRequest{State: started.Flow.State, Token: token})
	if refused != nil || done.Connection == nil {
		t.Fatalf("complete: %+v %+v", done, refused)
	}
	return svc, done.Connection.ID
}

func connectionState(t *testing.T, id string) string {
	t.Helper()
	row, err := testStore.Connection(context.Background(), connection.DefaultTenant, id)
	if err != nil {
		t.Fatal(err)
	}
	return row.State + "/" + row.InvalidReason
}

func TestAClickUpTokenRevokedInUseMarksItsConnectionAtOnce(t *testing.T) {
	ctx := context.Background()
	var revoked atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v2/user", func(w http.ResponseWriter, _ *http.Request) {
		if revoked.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]any{"id": 42, "username": "Ploeg Bot"}})
	})
	mux.HandleFunc("GET /api/v2/team", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"teams": []any{}})
	})
	mux.HandleFunc("POST /api/v2/task/{id}/comment", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	svc, id := connectedWithToken(t, connection.PortTracker, "clickup",
		connection.Instance{Kind: "clickup", URL: srv.URL, APIURL: srv.URL + "/api", AllowInsecureHTTP: true}, "pk_dispatch")
	bound, ok := runtimeTrackerConnections{svc: svc, st: testStore}.TrackerConnection(ctx, id)
	if !ok || bound.Tracker == nil {
		t.Fatalf("tracker connection = %+v, %v", bound, ok)
	}

	if err := bound.Tracker.Comment(ctx, "task-1", "hello"); err == nil {
		t.Fatal("a refused comment was posted")
	}
	if got := connectionState(t, id); got != "active/" {
		t.Fatalf("state after a refusal of one task while the token still works = %q, want active", got)
	}

	revoked.Store(true)
	if _, err := testPool.Exec(ctx, "UPDATE connections SET probe_claimed_at = NULL"); err != nil {
		t.Fatal(err)
	}
	row, err := testStore.Connection(ctx, connection.DefaultTenant, id)
	if err != nil {
		t.Fatal(err)
	}
	conns := clickupConnections{runtime: runtimeTrackerConnections{svc: svc, st: testStore}, reg: &trackerbinding.Registry{}}
	acting, ok := conns.connection(ctx, row)
	if !ok || acting.HC == nil {
		t.Fatalf("connection the ClickUp provider acts through = %+v, %v", acting, ok)
	}
	resp, err := acting.HC.Post(srv.URL+"/api/v2/task/task-1/comment", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := connectionState(t, id); got != "invalid/credential_refused" {
		t.Fatalf("state after a revoked token was used = %q, want invalid/credential_refused", got)
	}
}

func TestAGitLabTokenRevokedInUseMarksItsConnectionAtOnce(t *testing.T) {
	ctx := context.Background()
	const token = "glpat-owner-standin-1"
	uses := map[string]func(t *testing.T, svc *connection.Service, id string, targets *worktarget.Service, gl provider.ForgeProvider) error{
		"reading a merge request": func(_ *testing.T, _ *connection.Service, _ string, _ *worktarget.Service, gl provider.ForgeProvider) error {
			return gl.Comment(ctx, standInProject, 1, "hello")
		},
		"minting for a Run": func(t *testing.T, svc *connection.Service, id string, targets *worktarget.Service, _ provider.ForgeProvider) error {
			broker := &forgebroker.WithConnections{Resolve: connectionBroker(svc, targetProjects(targets))}
			svc.OnChange = broker.Forget
			_, err := broker.Mint(ctx, forgebroker.MintRequest{RunToken: "run-1", Owner: standInGroup, Repo: "app", Connection: id, RepositoryID: "300"})
			return err
		},
	}
	for name, use := range uses {
		t.Run(name, func(t *testing.T) {
			gitlab := newStandInGitLab(t)
			svc, id := connectedWithToken(t, connection.PortForge, "gitlab",
				connection.Instance{Kind: "gitlab", URL: gitlab.srv.URL, AllowInsecureHTTP: true}, token)
			if _, _, err := testStore.CreateWorkTarget(ctx, store.NewWorkTarget{Tenant: connection.DefaultTenant, Key: "app", Connection: id, Forge: "gitlab",
				Repository: standInProject, RepositoryID: "300", Branch: "main", Max: 10}, store.WorkTargetAudit{Actor: "test"}); err != nil {
				t.Fatal(err)
			}
			targets := &worktarget.Service{Store: testStore, Config: &config.TargetRegistration{Enabled: true}, Connections: targetConnections{svc: svc},
				Connectors: svc.Connectors, Instances: svc.Instances, DefaultForge: "gitlab"}
			if err := targets.Rebuild(ctx); err != nil {
				t.Fatal(err)
			}
			forges := map[string]provider.ForgeProvider{}
			runtimeForges(slog.New(slog.DiscardHandler), svc, forges, targets)
			if forges["gitlab"] == nil || targets.ActingConnection("gitlab", standInProject) != id {
				t.Fatalf("forges = %+v, live targets = %+v", forges, targets.Live())
			}

			gitlab.mu.Lock()
			for _, a := range gitlab.access {
				a.revoked = a.revoked || a.value == token
			}
			gitlab.mu.Unlock()
			if err := use(t, svc, id, targets, forges["gitlab"]); err == nil {
				t.Fatal("GitLab accepted a revoked token")
			}
			if got := connectionState(t, id); got != "invalid/credential_refused" {
				t.Fatalf("state after a revoked token was used = %q, want invalid/credential_refused", got)
			}
		})
	}
}

func TestRemovingAConnectionEndsTheTokenOfARunThatIsStillWorking(t *testing.T) {
	ctx := context.Background()
	gitlab := newStandInGitLab(t)
	svc, id := connectedWithToken(t, connection.PortForge, "gitlab",
		connection.Instance{Kind: "gitlab", URL: gitlab.srv.URL, AllowInsecureHTTP: true}, "glpat-owner-standin-1")
	broker := &forgebroker.WithConnections{Resolve: connectionBroker(svc, nil)}
	svc.OnChange = broker.Forget
	mint := func(run string) forgebroker.Credential {
		cred, err := broker.Mint(ctx, forgebroker.MintRequest{RunToken: run, Owner: standInGroup, Repo: "app", Connection: id, RepositoryID: "300"})
		if err != nil {
			t.Fatal(err)
		}
		return cred
	}
	works := func(token string) bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, gitlab.srv.URL+"/api/v4/projects/300", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("PRIVATE-TOKEN", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}
	working := mint("run-working")
	if !works(working.Token) {
		t.Fatal("the Run's token does not work before the removal")
	}
	broker.Forget(id)
	unknown := forgebroker.ConnectionIDPrefix + id + "|not-a-gitlab-credential"
	svc.RevokeMinted = revokeMinted(slog.New(slog.DiscardHandler), func(_ context.Context, prefix string) ([]string, error) {
		if prefix != forgebroker.ConnectionIDPrefix+id+"|" {
			t.Fatalf("asked for %q", prefix)
		}
		return []string{working.ID, unknown}, nil
	}, broker)

	left, refused := svc.Remove(ctx, connection.Caller{Consumer: "workbench", Person: "person-1", Via: "test"}, connection.PortForge, id)
	if refused != nil {
		t.Fatalf("remove: %+v", refused)
	}
	if works(working.Token) {
		t.Fatal("a Run still writes to the repository after its connection was removed")
	}
	if len(left) != 1 || left[0].Kind != "run_token" || left[0].ID != "not-a-gitlab-credential" {
		t.Fatalf("left = %+v; want the one token Ploeg could not revoke", left)
	}
}
