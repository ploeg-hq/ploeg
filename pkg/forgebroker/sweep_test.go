package forgebroker

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// allEndedBut answers for an installation that ran every Run it is asked
// about and has ended all of them but running.
func allEndedBut(running ...string) EndedRuns {
	return func(_ context.Context, runs []string) ([]string, error) {
		var ended []string
		for _, run := range runs {
			if !slices.ContainsFunc(running, func(token string) bool { return runPrefix(token) == run }) {
				ended = append(ended, run)
			}
		}
		return ended, nil
	}
}

// A claim takes its Lease before it mints, so a token the listing shows
// belongs to a Run that the Lease read after it reports. Reading the Leases
// first let a token minted mid-sweep look orphaned, and the sweep revoked a
// running worker's push rights.
func TestSweepOrphans_SparesATokenMintedWhileTheSweepRuns(t *testing.T) {
	listed := false
	var deleted []string
	srv := forgejoTokensAPI(t, "agent-builder", "bot-password", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		listed = true
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 7, "name": namePrefix + "ccccccccdddd-webgrip-ploeg"}})
	})
	ended := func(ctx context.Context, runs []string) ([]string, error) {
		if !listed {
			return runs, nil
		}
		return allEndedBut("ccccccccdddd0123456789")(ctx, runs)
	}

	b := &Forgejo{BaseURL: srv.URL, Bot: "agent-builder", Password: "bot-password"}
	if n, err := b.SweepOrphans(context.Background(), ended); err != nil || n != 0 {
		t.Fatalf("SweepOrphans = %d, %v; want 0, nil", n, err)
	}
	if len(deleted) != 0 {
		t.Errorf("the sweep revoked a leased Run's token: %v", deleted)
	}
}

// Forgejo pages the token list; an orphan past the first page must still be
// found.
func TestSweepOrphans_PagesThroughEveryToken(t *testing.T) {
	var deleted []string
	srv := forgejoTokensAPI(t, "agent-builder", "bot-password", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			parts := strings.Split(r.URL.Path, "/")
			deleted = append(deleted, parts[len(parts)-1])
			w.WriteHeader(http.StatusNoContent)
			return
		}
		page := []map[string]any{}
		switch r.URL.Query().Get("page") {
		case "1":
			for i := range sweepPageSize {
				page = append(page, map[string]any{"id": i, "name": "human-" + strconv.Itoa(i)})
			}
		case "2":
			page = append(page, map[string]any{"id": 99, "name": namePrefix + "eee-webgrip-ploeg"})
		}
		_ = json.NewEncoder(w).Encode(page)
	})

	b := &Forgejo{BaseURL: srv.URL, Bot: "agent-builder", Password: "bot-password"}
	n, err := b.SweepOrphans(context.Background(), allEndedBut())
	if err != nil || n != 1 {
		t.Fatalf("SweepOrphans = %d, %v; want 1, nil", n, err)
	}
	if len(deleted) != 1 || deleted[0] != namePrefix+"eee-webgrip-ploeg" {
		t.Errorf("deleted = %v, want the orphan on page 2", deleted)
	}
}

// One token the forge refuses to delete must not shield the others, and the
// error surfaces so the failure is logged and the next sweep retries it.
func TestSweepOrphans_ARefusedRevokeDoesNotStopTheRest(t *testing.T) {
	var deleted []string
	srv := forgejoTokensAPI(t, "agent-builder", "bot-password", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			if strings.Contains(r.URL.Path, "aaa") {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"id": 1, "name": namePrefix + "aaa-webgrip-ploeg"},
			{"id": 2, "name": namePrefix + "bbb-webgrip-ploeg"},
		})
	})

	b := &Forgejo{BaseURL: srv.URL, Bot: "agent-builder", Password: "bot-password"}
	n, err := b.SweepOrphans(context.Background(), allEndedBut())
	if err == nil || n != 1 || len(deleted) != 1 {
		t.Errorf("SweepOrphans = %d, %v, deleted %v; want 1 revoked and an error", n, err, deleted)
	}
}

// Two installations can mint as the same forge user, such as staging beside
// production. Each sees the other's tokens in the listing, and revoking one
// stops a Run it knows nothing about.
func TestSweepOrphans_LeavesATokenOfAnotherInstallation(t *testing.T) {
	var deleted []string
	srv := forgejoTokensAPI(t, "agent-builder", "bot-password", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			parts := strings.Split(r.URL.Path, "/")
			deleted = append(deleted, parts[len(parts)-1])
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"id": 1, "name": namePrefix + "aaaaaaaaaaaa-acme-widgets"},
			{"id": 2, "name": namePrefix + "bbbbbbbbbbbb-acme-widgets"},
		})
	})
	var asked []string
	onlyKnows := func(_ context.Context, runs []string) ([]string, error) {
		asked = runs
		return []string{"aaaaaaaaaaaa"}, nil
	}

	b := &Forgejo{BaseURL: srv.URL, Bot: "agent-builder", Password: "bot-password"}
	n, err := b.SweepOrphans(context.Background(), onlyKnows)
	if err != nil || n != 1 || len(deleted) != 1 || deleted[0] != namePrefix+"aaaaaaaaaaaa-acme-widgets" {
		t.Fatalf("SweepOrphans = %d, %v, deleted %v; want only this installation's ended Run", n, err, deleted)
	}
	if !slices.Equal(asked, []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"}) {
		t.Fatalf("asked about %v, want every Run a token names", asked)
	}
}
