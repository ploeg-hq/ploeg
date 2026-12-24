package worker

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

const (
	ownNumber     = "7"
	othersNumber  = "8"
	forkNumber    = "9"
	unknownNumber = "10"
	brokenNumber  = "11"
	orphanNumber  = "12"
)

func githubPull(branch string, headRepo, baseRepo int) string {
	return fmt.Sprintf(`{"head":{"ref":%q,"repo":{"id":%d}},"base":{"ref":"main","repo":{"id":%d}}}`, branch, headRepo, baseRepo)
}

func gitlabMerge(branch string, source, target int) string {
	return fmt.Sprintf(`{"source_branch":%q,"target_branch":"main","source_project_id":%d,"target_project_id":%d}`, branch, source, target)
}

type pullForge struct {
	name  string
	repo  harness.RepoRef
	pulls string
	edit  string
	note  func(number string) string
	forge map[string]string
}

func pullForges() []pullForge {
	github := map[string]string{
		ownNumber:    githubPull(writerBranch, 4, 4),
		othersNumber: githubPull("someone/else", 4, 4),
		forkNumber:   githubPull(writerBranch, 5, 4),
		orphanNumber: `{"head":{"ref":"` + writerBranch + `","repo":null},"base":{"ref":"main","repo":{"id":4}}}`,
	}
	gitlab := map[string]string{
		ownNumber:    gitlabMerge(writerBranch, 4, 4),
		othersNumber: gitlabMerge("someone/else", 4, 4),
		forkNumber:   gitlabMerge(writerBranch, 5, 4),
		orphanNumber: `{"source_branch":"` + writerBranch + `","source_project_id":null,"target_project_id":4}`,
	}
	const forgejoAPI, githubAPI = "/api/v1/repos/webgrip/example", "/api/v3/repos/webgrip/example"
	const gitlabAPI = "/api/v4/projects/webgrip%2Fexample"
	return []pullForge{
		{name: "forgejo", repo: harness.RepoRef{}, pulls: forgejoAPI + "/pulls/", edit: http.MethodPatch,
			note: func(n string) string { return forgejoAPI + "/issues/" + n + "/comments" }, forge: github},
		{name: "github", repo: harness.RepoRef{Forge: harness.ForgeGitHub}, pulls: githubAPI + "/pulls/", edit: http.MethodPatch,
			note: func(n string) string { return githubAPI + "/issues/" + n + "/comments" }, forge: github},
		{name: "gitlab", repo: harness.RepoRef{Forge: harness.ForgeGitLab}, pulls: gitlabAPI + "/merge_requests/", edit: http.MethodPut,
			note: func(n string) string { return gitlabAPI + "/merge_requests/" + n + "/notes" }, forge: gitlab},
	}
}

func (f pullForge) start(t *testing.T) (*forgeTokenProxy, *forgeSeen) {
	t.Helper()
	seen := &forgeSeen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.mu.Lock()
		seen.requests = append(seen.requests, r.Clone(r.Context()))
		seen.mu.Unlock()
		number, lookup := strings.CutPrefix(r.URL.EscapedPath(), f.pulls)
		if r.Method != http.MethodGet || !lookup {
			return
		}
		if number == brokenNumber {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		answer, known := f.forge[number]
		if !known {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	f.repo.ForgeURL, f.repo.Owner, f.repo.Name = srv.URL, "webgrip", "example"
	return startTestForgeProxy(t, f.repo), seen
}

func (s *forgeSeen) writes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	writes := 0
	for _, r := range s.requests {
		if r.Method != http.MethodGet {
			writes++
		}
	}
	return writes
}

func refusedWith(t *testing.T, p *forgeTokenProxy, method, path string) string {
	t.Helper()
	req, err := http.NewRequest(method, p.baseURL+path, strings.NewReader(`{"body":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token "+p.placeholder)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.Header.Get(RefusalHeader)
}

func TestForgeProxyLetsARunChangeOnlyItsOwnPullRequest(t *testing.T) {
	for _, forge := range pullForges() {
		t.Run(forge.name, func(t *testing.T) {
			p, seen := forge.start(t)
			for number, want := range map[string]refusalReason{
				othersNumber:  refusalOtherPullRequest,
				forkNumber:    refusalOtherPullRequest,
				orphanNumber:  refusalOtherPullRequest,
				unknownNumber: refusalOtherPullRequest,
				brokenNumber:  refusalUnverifiedPullRequest,
			} {
				if got := refusedWith(t, p, forge.edit, forge.pulls+number); got != string(want) {
					t.Errorf("editing %s was refused with %q, want %s", number, got, want)
				}
				if got := refusedWith(t, p, http.MethodPost, forge.note(number)); got != string(want) {
					t.Errorf("commenting on %s was refused with %q, want %s", number, got, want)
				}
			}
			if n := seen.writes(); n != 0 {
				t.Fatalf("%d refused writes reached the forge", n)
			}
			if got := refusedWith(t, p, forge.edit, forge.pulls+ownNumber); got != "" {
				t.Errorf("editing the Run's own pull request was refused with %q", got)
			}
			if got := refusedWith(t, p, http.MethodPost, forge.note(ownNumber)); got != "" {
				t.Errorf("commenting on the Run's own pull request was refused with %q", got)
			}
			if n := seen.writes(); n != 2 {
				t.Fatalf("%d of the Run's 2 own writes reached the forge", n)
			}
		})
	}
}

func TestForgeProxyAsksTheForgeOnceWhoseThePullRequestIs(t *testing.T) {
	forge := pullForges()[0]
	p, seen := forge.start(t)
	for range 3 {
		if got := refusedWith(t, p, http.MethodPost, forge.note(ownNumber)); got != "" {
			t.Fatalf("commenting on the Run's own pull request was refused with %q", got)
		}
	}
	if lookups := seen.count() - seen.writes(); lookups != 1 {
		t.Fatalf("the proxy asked the forge %d times, want once", lookups)
	}
}

func TestForgeProxyRefusesANoteOnAGitLabIssue(t *testing.T) {
	p, seen := pullForges()[2].start(t)
	if got := refusedWith(t, p, http.MethodPost, "/api/v4/projects/webgrip%2Fexample/issues/"+ownNumber+"/notes"); got != string(refusalForbiddenEndpoint) {
		t.Fatalf("a note on an issue was refused with %q, want %s", got, refusalForbiddenEndpoint)
	}
	if seen.count() != 0 {
		t.Fatal("a note on an issue reached the forge")
	}
}
