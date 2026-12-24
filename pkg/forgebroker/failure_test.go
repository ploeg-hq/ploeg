package forgebroker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMintFailureNamesTheCauseAndNeverRepeatsTheForge(t *testing.T) {
	answer := http.StatusUnauthorized
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(answer)
		_, _ = w.Write([]byte("words of the forge"))
	}))
	t.Cleanup(srv.Close)
	mint := func(b Broker) string {
		_, err := b.Mint(context.Background(), MintRequest{RunToken: "0123456789abcdef", Owner: "acme", Repo: "shop"})
		if err == nil {
			t.Fatal("the mint succeeded")
		}
		if answer != 0 && !strings.Contains(err.Error(), "words of the forge") {
			t.Fatalf("the error for ploegd's log lost the forge's answer: %v", err)
		}
		return MintFailure(err)
	}
	forgejo := &Forgejo{BaseURL: srv.URL, Bot: "agent-builder", Password: "expired"}
	gitlab := &GitLab{APIURL: srv.URL, Token: "expired"}
	for status, want := range map[int]string{
		http.StatusUnauthorized: "the forge refused the account ploegd mints with (HTTP 401)",
		http.StatusForbidden:    "the forge refused the account ploegd mints with (HTTP 403)",
		http.StatusBadGateway:   "the forge answered HTTP 502",
	} {
		answer = status
		if got := mint(forgejo); got != want {
			t.Errorf("Forgejo, HTTP %d: %q, want %q", status, got, want)
		}
		if got := mint(gitlab); got != want {
			t.Errorf("GitLab, HTTP %d: %q, want %q", status, got, want)
		}
	}
	srv.Close()
	answer = 0
	if got := mint(forgejo); got != "the forge did not answer" {
		t.Errorf("an unreachable forge reads %q", got)
	}
	if got := MintFailure(errors.New("anything else")); got != "" {
		t.Errorf("an unknown cause reads %q, want nothing", got)
	}
}
