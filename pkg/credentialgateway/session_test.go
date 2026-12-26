package credentialgateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
	"github.com/ploeg-hq/ploeg/pkg/kubeauth"
)

const (
	routineToken      = "sk-ant-cc-session-token-0123456789"
	otherEnvToken     = "sk-ant-cc-other-environment-token-01"
	settledToken      = "sk-ant-cc-settled-run-token-0123456"
	unfiredToken      = "sk-ant-cc-unfired-session-token-0123"
	gitlabToken       = "sk-ant-cc-gitlab-session-token-01234"
	runnerUID         = "runner-uid-1"
	runnerName        = "ploeg-claude-runner-abc"
	sessionPodsSelect = "app.kubernetes.io/name=ploeg-claude-runner-session"
)

func runnerPod(session string) kubeauth.Pod {
	return kubeauth.Pod{Name: runnerName, UID: runnerUID, IP: "127.0.0.1", Phase: "Running", OwnerKind: "Job",
		Annotations: map[string]string{sessionAnnotation: session}}
}

type sessionFixture struct {
	forge   *seen
	reports *seen
	pods    *fakePods
	asked   []gatewaycontract.SessionGrantRequest
	audits  []gatewaycontract.AuditBatch
	mu      sync.Mutex
	url     string
	gateway *Gateway
}

func newSessionFixture(t *testing.T) *sessionFixture {
	t.Helper()
	f := &sessionFixture{forge: &seen{}, reports: &seen{}, pods: &fakePods{}}
	f.pods.set(runnerPod("session_01ROUTINE"))
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.forge.add(r)
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fwidgets/merge_requests/1":
			_, _ = io.WriteString(w, `{"iid":1,"source_branch":"agent/vik-9","source_project_id":4,"target_project_id":4}`)
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fwidgets/merge_requests/2":
			_, _ = io.WriteString(w, `{"iid":2,"source_branch":"someone-elses-branch","source_project_id":4,"target_project_id":4}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/acme/widgets/pulls/1":
			_, _ = io.WriteString(w, `{"number":1,"head":{"ref":"agent/vik-9","repo":{"id":4}},"base":{"ref":"main","repo":{"id":4}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/acme/widgets/pulls/2":
			_, _ = io.WriteString(w, `{"number":2,"head":{"ref":"someone-elses-branch","repo":{"id":4}},"base":{"ref":"main","repo":{"id":4}}}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/acme/widgets/pulls/"):
			http.NotFound(w, r)
		default:
			_, _ = io.WriteString(w, "[]")
		}
	}))
	t.Cleanup(forge.Close)
	ploegd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == sessionReportPath || r.URL.Path == sessionStepsPath {
			f.reports.add(r)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Header.Get(gatewaycontract.AuthorizationHeader) != "Bearer "+gatewaySAToken {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == gatewaycontract.AuditPath {
			var batch gatewaycontract.AuditBatch
			_ = json.NewDecoder(r.Body).Decode(&batch)
			f.mu.Lock()
			f.audits = append(f.audits, batch)
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path != gatewaycontract.SessionGrantsPath {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req gatewaycontract.SessionGrantRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.asked = append(f.asked, req)
		f.mu.Unlock()
		switch req.SessionToken {
		case routineToken, gitlabToken:
			dialect := "forgejo"
			if req.SessionToken == gitlabToken {
				dialect = "gitlab"
			}
			_ = json.NewEncoder(w).Encode(gatewaycontract.Grant{
				Run: "run-9", WorkItem: "9", Team: "pewter", Role: "builder", Writes: true, Branch: "agent/vik-9",
				ForgeDialect: dialect, ForgeURL: forge.URL, Owner: "acme", Repo: "widgets", BaseBranch: "main", ForgeToken: realForgeToken,
				Pin:           gatewaycontract.Pin{Namespace: "runs", PodName: runnerName, PodUID: runnerUID, PodIP: req.SourceIP},
				ClaudeSession: "01ROUTINE", Title: "Add a health check", Reference: "VIK-9", Deadline: time.Now().Add(time.Hour),
			})
		case settledToken:
			http.Error(w, "settled", http.StatusGone)
		case unfiredToken:
			http.Error(w, "session_unknown", http.StatusNotFound)
		default:
			http.Error(w, "session_refused", http.StatusForbidden)
		}
	}))
	t.Cleanup(ploegd.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(gatewaySAToken), 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := New(Config{Namespace: "runs", PloegdURL: ploegd.URL, TokenFile: tokenFile, Bootstraps: map[string]string{"pewter--builder": bootstrapToken},
		Pods: f.pods, SessionPodSelector: sessionPodsSelect, ScratchDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.gateway = g
	session := httptest.NewServer(g.SessionHandler())
	t.Cleanup(session.Close)
	f.url = session.URL
	return f
}

func jsonRequest(token string) map[string]string {
	header := bearer(token)
	header["Content-Type"] = "application/json"
	return header
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func TestARoutineSessionReachesTheForgeOnlyWithTheMintedCredential(t *testing.T) {
	f := newSessionFixture(t)
	resp, err := http.DefaultClient.Do(func() *http.Request {
		r, _ := http.NewRequest(http.MethodGet, f.url+sessionRunPath, nil)
		r.Header.Set("Authorization", "Bearer "+routineToken)
		return r
	}())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var run SessionRun
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &run) != nil || run.Repository != "acme/widgets" || run.Branch != "agent/vik-9" ||
		run.BaseBranch != "main" || strings.Contains(string(body), realForgeToken) {
		t.Fatalf("run = %d %s", resp.StatusCode, body)
	}
	if got := do(t, http.MethodGet, f.url+"/api/v1/repos/acme/widgets/pulls", nil, bearer(routineToken)); got.StatusCode != http.StatusOK {
		t.Fatalf("pulls = %d", got.StatusCode)
	}
	last := f.forge.last()
	if last == nil || last.Header.Get("Authorization") != "token "+realForgeToken {
		t.Fatalf("the forge saw %v, want the minted credential", last)
	}
	if f.asked[0].PodName != runnerName || f.asked[0].SourceUID != runnerUID {
		t.Fatalf("ploegd was asked for pod %+v, want the runner pod", f.asked[0])
	}
	if got := do(t, http.MethodPost, f.url+sessionReportPath, strings.NewReader(`{"exitReason":"completed"}`), bearer(routineToken)); got.StatusCode != http.StatusNoContent ||
		f.reports.last().Header.Get("Authorization") != "Bearer "+routineToken {
		t.Fatalf("report = %d, want it passed to ploegd with the session token alone", got.StatusCode)
	}
	if err := f.gateway.FlushAudit(context.Background()); err != nil {
		t.Fatal(err)
	}
	reported := false
	for _, batch := range f.audits {
		for _, use := range batch.Uses {
			if use.RunToken == "run-9" && use.Family == FamilyPloegd && use.Credential == "session_token" && use.Requests == 1 {
				reported = true
			}
		}
	}
	if !reported {
		t.Fatalf("the report reached ploegd unaudited: %+v", f.audits)
	}
	if got := do(t, http.MethodGet, f.url+"/api/v1/repos/acme/widgets/pulls", nil, bearer(routineToken)); got.StatusCode != http.StatusForbidden ||
		got.Header.Get(gatewaycontract.RefusalHeader) != gatewaycontract.RefusedRunSettled {
		t.Fatalf("after its report the session's forge access = %d, want run_settled", got.StatusCode)
	}
}

func TestARoutineSessionIsRefusedBeforeTheForgeUnlessItIsItsRunnersOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		token  string
		pod    *kubeauth.Pod
		want   int
		reason string
	}{
		"no session token":           {"", nil, http.StatusForbidden, gatewaycontract.RefusedNoSession},
		"the Run's capability":       {runCapability, nil, http.StatusForbidden, gatewaycontract.RefusedNoSession},
		"another environment":        {otherEnvToken, nil, http.StatusForbidden, gatewaycontract.RefusedSession},
		"a settled Run":              {settledToken, nil, http.StatusForbidden, gatewaycontract.RefusedRunSettled},
		"a session no routine fired": {unfiredToken, nil, http.StatusNotFound, gatewaycontract.RefusedSessionNone},
		"a pod started for another session": {routineToken, func() *kubeauth.Pod { p := runnerPod("session_01OTHER"); return &p }(),
			http.StatusForbidden, gatewaycontract.RefusedPin},
		"a pod no Job owns": {routineToken, func() *kubeauth.Pod { p := runnerPod("session_01ROUTINE"); p.OwnerKind = ""; return &p }(),
			http.StatusForbidden, gatewaycontract.RefusedPin},
		"another runner pod": {routineToken, func() *kubeauth.Pod { p := runnerPod("session_01ROUTINE"); p.UID = "runner-uid-2"; return &p }(),
			http.StatusForbidden, gatewaycontract.RefusedPin},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSessionFixture(t)
			if tc.pod != nil {
				f.pods.set(*tc.pod)
			}
			headers := map[string]string{}
			if tc.token != "" {
				headers = bearer(tc.token)
			}
			got := do(t, http.MethodPost, f.url+"/acme/widgets.git/git-receive-pack", strings.NewReader(pushBody("refs/heads/agent/vik-9", false)), headers)
			if got.StatusCode != tc.want || got.Header.Get(gatewaycontract.RefusalHeader) != tc.reason {
				t.Fatalf("push = %d %q, want %d %q", got.StatusCode, got.Header.Get(gatewaycontract.RefusalHeader), tc.want, tc.reason)
			}
			if f.forge.count() != 0 {
				t.Fatal("a refused session request reached the forge")
			}
		})
	}
}

func TestARoutineSessionsPushIsFencedToItsRunBranch(t *testing.T) {
	f := newSessionFixture(t)
	got := do(t, http.MethodPost, f.url+"/acme/widgets.git/git-receive-pack", strings.NewReader(pushBody("refs/heads/main", false)), bearer(routineToken))
	if got.StatusCode != http.StatusForbidden || f.forge.count() != 0 {
		t.Fatalf("push to main = %d, forge saw %d", got.StatusCode, f.forge.count())
	}
	if got := do(t, http.MethodGet, f.url+"/api/v1/repos/acme/other/pulls", nil, bearer(routineToken)); got.StatusCode != http.StatusForbidden || f.forge.count() != 0 {
		t.Fatalf("another repository = %d", got.StatusCode)
	}
}

func TestARoutineSessionWritesOnlyItsOwnRunBranchsPullRequest(t *testing.T) {
	f := newSessionFixture(t)
	writes := func() []string {
		f.forge.mu.Lock()
		defer f.forge.mu.Unlock()
		var out []string
		for _, r := range f.forge.requests {
			if r.Method != http.MethodGet {
				out = append(out, r.Method+" "+r.URL.Path)
			}
		}
		return out
	}
	for _, tc := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"a pull request from another branch", http.MethodPost, "/api/v1/repos/acme/widgets/pulls", `{"head":"main","base":"agent/vik-9","title":"x"}`, http.StatusForbidden},
		{"a pull request onto another base", http.MethodPost, "/api/v1/repos/acme/widgets/pulls", `{"head":"agent/vik-9","base":"release","title":"x"}`, http.StatusForbidden},
		{"another pull request edited", http.MethodPatch, "/api/v1/repos/acme/widgets/pulls/2", `{"state":"closed"}`, http.StatusForbidden},
		{"a comment on another pull request", http.MethodPost, "/api/v1/repos/acme/widgets/issues/2/comments", `{"body":"x"}`, http.StatusForbidden},
		{"a comment on an issue the forge does not know", http.MethodPost, "/api/v1/repos/acme/widgets/issues/7/comments", `{"body":"x"}`, http.StatusForbidden},
	} {
		got := do(t, tc.method, f.url+tc.path, strings.NewReader(tc.body), bearer(routineToken))
		if got.StatusCode != tc.want || got.Header.Get(gatewaycontract.RefusalHeader) != gatewaycontract.RefusedPullRequest {
			t.Fatalf("%s = %d %q, want %d %s", tc.name, got.StatusCode, got.Header.Get(gatewaycontract.RefusalHeader), tc.want, gatewaycontract.RefusedPullRequest)
		}
	}
	if w := writes(); len(w) != 0 {
		t.Fatalf("refused writes reached the forge: %v", w)
	}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/repos/acme/widgets/pulls", `{"head":"agent/vik-9","base":"main","title":"x"}`},
		{http.MethodPatch, "/api/v1/repos/acme/widgets/pulls/1", `{"body":"x"}`},
		{http.MethodPost, "/api/v1/repos/acme/widgets/issues/1/comments", `{"body":"x"}`},
	} {
		if got := do(t, tc.method, f.url+tc.path, strings.NewReader(tc.body), bearer(routineToken)); got.StatusCode != http.StatusOK {
			t.Fatalf("%s %s on the Run's own pull request = %d %q", tc.method, tc.path, got.StatusCode, got.Header.Get(gatewaycontract.RefusalHeader))
		}
	}
	if w := writes(); len(w) != 3 {
		t.Fatalf("the Run's own pull request writes reaching the forge = %v, want 3", w)
	}
}

func TestARoutineSessionWritesOnlyItsOwnRunBranchsMergeRequestOnGitLab(t *testing.T) {
	f := newSessionFixture(t)
	writes := func() []string {
		f.forge.mu.Lock()
		defer f.forge.mu.Unlock()
		var out []string
		for _, r := range f.forge.requests {
			if r.Method != http.MethodGet {
				out = append(out, r.Method+" "+r.URL.EscapedPath())
			}
		}
		return out
	}
	const project = "/api/v4/projects/acme%2Fwidgets"
	for _, tc := range []struct{ name, method, path, body string }{
		{"a merge request from another branch", http.MethodPost, project + "/merge_requests", `{"source_branch":"main","target_branch":"agent/vik-9","title":"x"}`},
		{"a merge request onto another base", http.MethodPost, project + "/merge_requests", `{"source_branch":"agent/vik-9","target_branch":"release","title":"x"}`},
		{"a merge request into another project", http.MethodPost, project + "/merge_requests", `{"source_branch":"agent/vik-9","target_branch":"main","target_project_id":42,"title":"x"}`},
		{"another merge request edited", http.MethodPut, project + "/merge_requests/2", `{"state_event":"close"}`},
		{"a note on another merge request", http.MethodPost, project + "/merge_requests/2/notes", `{"body":"x"}`},
		{"a note on an issue", http.MethodPost, project + "/issues/1/notes", `{"body":"x"}`},
	} {
		got := do(t, tc.method, f.url+tc.path, strings.NewReader(tc.body), jsonRequest(gitlabToken))
		if got.StatusCode != http.StatusForbidden || got.Header.Get(gatewaycontract.RefusalHeader) != gatewaycontract.RefusedPullRequest {
			t.Fatalf("%s = %d %q, want 403 %s", tc.name, got.StatusCode, got.Header.Get(gatewaycontract.RefusalHeader), gatewaycontract.RefusedPullRequest)
		}
	}
	if w := writes(); len(w) != 0 {
		t.Fatalf("refused writes reached the forge: %v", w)
	}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, project + "/merge_requests", `{"source_branch":"agent/vik-9","target_branch":"main","title":"x"}`},
		{http.MethodPut, project + "/merge_requests/1", `{"description":"x"}`},
		{http.MethodPost, project + "/merge_requests/1/notes", `{"body":"x"}`},
	} {
		if got := do(t, tc.method, f.url+tc.path, strings.NewReader(tc.body), jsonRequest(gitlabToken)); got.StatusCode != http.StatusOK {
			t.Fatalf("%s %s on the Run's own merge request = %d %q", tc.method, tc.path, got.StatusCode, got.Header.Get(gatewaycontract.RefusalHeader))
		}
	}
	if w := writes(); len(w) != 3 {
		t.Fatalf("the Run's own merge request writes reaching the forge = %v, want 3", w)
	}
	for _, tc := range []struct{ name, method, path, body string }{
		{"a quick action in a note", http.MethodPost, project + "/merge_requests/1/notes", `{"body":"Done.\n/approve"}`},
		{"a quick action in a description", http.MethodPut, project + "/merge_requests/1", `{"description":"/target_branch release"}`},
	} {
		got := do(t, tc.method, f.url+tc.path, strings.NewReader(tc.body), jsonRequest(gitlabToken))
		if got.StatusCode != http.StatusForbidden || got.Header.Get(gatewaycontract.RefusalHeader) != "quick_action" {
			t.Fatalf("%s = %d %q, want 403 quick_action", tc.name, got.StatusCode, got.Header.Get(gatewaycontract.RefusalHeader))
		}
	}
	if w := writes(); len(w) != 3 {
		t.Fatalf("a quick action reached the forge: %v", w)
	}
	if last := f.forge.last(); last == nil || last.Header.Get("PRIVATE-TOKEN") != realForgeToken && last.Header.Get("Authorization") != "Bearer "+realForgeToken {
		t.Fatalf("the forge saw %v, want the minted credential", last)
	}
}

func TestASessionsStepsReachPloegdAndLeaveItsRunOpen(t *testing.T) {
	f := newSessionFixture(t)
	if got := do(t, http.MethodPost, f.url+sessionStepsPath, strings.NewReader(`{"entries":[]}`), bearer(routineToken)); got.StatusCode != http.StatusNoContent {
		t.Fatalf("steps = %d", got.StatusCode)
	}
	if last := f.reports.last(); last == nil || last.URL.Path != sessionStepsPath || last.Header.Get("Authorization") != "Bearer "+routineToken {
		t.Fatalf("ploegd saw %v, want the steps with the session token alone", last)
	}
	if got := do(t, http.MethodGet, f.url+"/api/v1/repos/acme/widgets/pulls", nil, bearer(routineToken)); got.StatusCode != http.StatusOK {
		t.Fatalf("after its steps the session's forge access = %d, want it kept until the report", got.StatusCode)
	}
}

func TestARoutineSessionSettlesBeforeItsReportIsAnswered(t *testing.T) {
	f := newSessionFixture(t)
	r := httptest.NewRequest(http.MethodPost, sessionReportPath, strings.NewReader(`{"exitReason":"completed"}`))
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("Authorization", "Bearer "+routineToken)
	w := &settledAtHeader{ResponseRecorder: httptest.NewRecorder(), gateway: f.gateway, run: "run-9"}
	f.gateway.SessionHandler().ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || !w.settled {
		t.Fatalf("report answered %d with the Run settled %v, want 204 and true", w.Code, w.settled)
	}
}
