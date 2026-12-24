package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestAVerificationCommandCannotReachTheForgeWithWhatTheAgentLeftBehind(t *testing.T) {
	forge := newWriterForge(t, false, pullsForPushedBranch)
	leftBehind := filepath.Join(t.TempDir(), "forge-access")
	deliverAndLeaveTheForgeAccessBehind := `{ printf '\nfunc delivered() {}\n' >> main.go
      git -c user.name=t -c user.email=t@example.com commit -qam deliver
      git push -q origin HEAD:refs/heads/` + writerBranch + `
      export -p | grep GIT_CONFIG > ` + leftBehind + `; } >/dev/null 2>&1`
	pushWithIt := `. ` + leftBehind + ` && git -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m tampered && ` +
		`git push -q origin HEAD:refs/heads/` + writerBranch

	var rec checkpointRecorder
	logs, log := newCapturedLog()
	w := New(Config{APIURL: rec.server(t), ForgeURL: forge.url, DefaultForge: harness.ForgeForgejo, BuilderToken: "tok",
		RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development", WorkDir: t.TempDir(),
		ForgeTokenIsolation: ForgeTokenIsolationProxy, VerifyCommands: []string{pushWithIt}},
		acpAgentDuringPrompt(t, deliverAndLeaveTheForgeAccessBehind), llmbroker.Static{}, log)
	claimed := &ClaimResponse{RunToken: "rt", Role: "builder", Writes: true, WorkItem: work.WorkItem{ID: "1", ExternalID: "7", Title: "t"}}
	report := w.execute(context.Background(), claimed, writerBranch, "trace", "", "")

	v := report.Verification
	if v == nil || v.Result != harness.VerificationFailed {
		t.Fatalf("verification = %+v, want its push refused; outcome %s: %s", v, report.Outcome, report.StuckReason)
	}
	if head := forge.branchHead(); head != v.Commit {
		t.Errorf("branch head = %s, want the delivered commit %s: a verification command moved it through the forge proxy", head, v.Commit)
	}
	refused := logs.refusals(t)
	if len(refused) == 0 {
		t.Fatal("the push never reached the forge proxy, so this test proves nothing about it")
	}
	for _, line := range refused {
		if line["reason"] != string(refusalHarnessFinished) {
			t.Errorf("the proxy refused with %v, want %s", line["reason"], refusalHarnessFinished)
		}
	}
}

func TestForgeProxyAbortsWhatItIsStillForwardingWhenTheHarnessFinishes(t *testing.T) {
	arrived, aborted := make(chan struct{}), make(chan struct{})
	forge := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
		close(aborted)
	}))
	t.Cleanup(forge.Close)
	p := startTestForgeProxy(t, harness.RepoRef{ForgeURL: forge.URL, Owner: "webgrip", Name: "example"})
	req, err := http.NewRequest(http.MethodGet, p.baseURL+"/api/v1/repos/webgrip/example/pulls", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token "+p.placeholder)
	answered := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			err = resp.Body.Close()
		}
		answered <- err
	}()
	<-arrived
	p.endHarnessAccess()

	select {
	case <-aborted:
	case <-time.After(10 * time.Second):
		t.Fatal("a request the harness left open still runs against the forge")
	}
	if err := <-answered; err != nil {
		t.Errorf("the proxy gave the aborted request no answer: %v", err)
	}
}
