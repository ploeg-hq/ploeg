package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

type gatewayPrepareRig struct {
	bare, checkout, remote string
}

func newGatewayPrepareRig(t *testing.T, base map[string]string, shape ...func(*FencedForgeRun)) *gatewayPrepareRig {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git is not available")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend is not available")
	}
	projects := t.TempDir()
	bare := filepath.Join(projects, "webgrip", "example.git")
	gitIn(t, "", "init", "--bare", bare)
	gitIn(t, bare, "config", "http.receivepack", "true")
	seed := t.TempDir()
	writeTree(t, seed, base)
	gitIn(t, seed, "init")
	gitIn(t, seed, "add", ".")
	gitIn(t, seed, "commit", "-m", "base")
	gitIn(t, seed, "push", bare, "HEAD:refs/heads/development")
	forge := httptest.NewServer(&cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + projects, "GIT_HTTP_EXPORT_ALL=1"}})
	t.Cleanup(forge.Close)
	run := FencedForgeRun{
		Repo:   harness.RepoRef{ForgeURL: forge.URL, Owner: "webgrip", Name: "example", BaseBranch: "development"},
		Writes: true, Branch: writerBranch, Prepares: true, ScratchDir: t.TempDir(),
		Token: func(context.Context) string { return "real-forge-token" },
	}
	for _, f := range shape {
		f(&run)
	}
	fenced, err := NewFencedForge(run)
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(fenced)
	t.Cleanup(gateway.Close)
	remote, err := plainURL(gateway.URL, "webgrip", "example")
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(t.TempDir(), "clone")
	gitIn(t, "", "clone", "--branch", "development", bare, checkout)
	gitIn(t, checkout, "checkout", "-b", writerBranch)
	return &gatewayPrepareRig{bare: bare, checkout: checkout, remote: remote}
}

func (rig *gatewayPrepareRig) commitAndPush(t *testing.T, files map[string]string) error {
	t.Helper()
	writeTree(t, rig.checkout, files)
	gitIn(t, rig.checkout, "add", "-A")
	gitIn(t, rig.checkout, "commit", "-m", "prepare")
	cmd := exec.Command("git", "push", rig.remote, "HEAD:refs/heads/"+writerBranch)
	cmd.Dir = rig.checkout
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("push: %s", out)
	}
	return err
}

func (rig *gatewayPrepareRig) forgeHasBranch(t *testing.T) bool {
	out, _ := exec.Command("git", "-C", rig.bare, "show-ref").CombinedOutput()
	return strings.Contains(string(out), "refs/heads/"+writerBranch)
}

func TestTheGatewayFencesAPrepareRunsPushFromThePushedPack(t *testing.T) {
	rig := newGatewayPrepareRig(t, map[string]string{"main.go": "package main\n"})
	if err := rig.commitAndPush(t, map[string]string{"AGENTS.md": "# Example\n"}); err != nil {
		t.Fatalf("pushing only AGENTS.md through the gateway was refused: %v", err)
	}
	if !rig.forgeHasBranch(t) {
		t.Fatal("the run branch did not reach the forge")
	}
}

func TestTheGatewayRefusesAPrepareRunsPushOutsideItsDeliverable(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"another path as well": {"AGENTS.md": "# x\n", "main.go": "package main\n\nfunc main() {}\n"},
		"a nested AGENTS.md":   {"docs/AGENTS.md": "# x\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newGatewayPrepareRig(t, map[string]string{"main.go": "package main\n"})
			if err := rig.commitAndPush(t, files); err == nil {
				t.Fatal("a push outside the deliverable passed the gateway")
			}
			if rig.forgeHasBranch(t) {
				t.Fatal("the forge has the run branch after a refused push")
			}
		})
	}
}

func TestTheGatewayRefusesAPrepareRunsPushWithPushOptions(t *testing.T) {
	rig := newGatewayPrepareRig(t, map[string]string{"main.go": "package main\n"})
	body := pushBodyWithOption(oldID+" "+newID+" refs/heads/"+writerBranch, "merge_request.create")
	resp, err := http.Post(rig.remote+"/git-receive-pack", "application/x-git-receive-pack-request", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get(RefusalHeader); got != string(refusalPushOptions) {
		t.Fatalf("status %d reason %q, want %s", resp.StatusCode, got, refusalPushOptions)
	}
}

func TestTheGatewayFencesAnOpenHandsRunOffTheRepositoryHooksFile(t *testing.T) {
	openHands := func(r *FencedForgeRun) { r.Prepares, r.LoadsRepositoryHooks = false, true }
	rig := newGatewayPrepareRig(t, map[string]string{"main.go": "package main\n"}, openHands)
	if err := rig.commitAndPush(t, map[string]string{"main.go": "package main\n\nfunc main() {}\n"}); err != nil {
		t.Fatalf("an OpenHands push that leaves the hooks file alone was refused: %v", err)
	}
	rig = newGatewayPrepareRig(t, map[string]string{"main.go": "package main\n"}, openHands)
	if err := rig.commitAndPush(t, map[string]string{".openhands/hooks.json": "{}\n"}); err == nil {
		t.Fatal("an OpenHands push that adds the hooks file passed the gateway")
	}
	if rig.forgeHasBranch(t) {
		t.Fatal("the forge has the run branch after a refused push")
	}
}

func TestTheGatewayLetsARunReadBackThePullRequestItOpened(t *testing.T) {
	const branch, head = "agent/CU-1", "9f2c1e7"
	for _, c := range []struct {
		dialect, lists, pull string
	}{
		{harness.ForgeForgejo, "/api/v1/repos/group/example/pulls",
			`[{"number":7,"head":{"ref":"agent/CU-1","sha":"9f2c1e7","repo":{"full_name":"group/example"}},
				"base":{"ref":"development","repo":{"full_name":"group/example"}}}]`},
		{harness.ForgeGitHub, "/api/v3/repos/group/example/pulls",
			`[{"number":7,"head":{"ref":"agent/CU-1","sha":"9f2c1e7","repo":{"full_name":"group/example"}},
				"base":{"ref":"development","repo":{"full_name":"group/example"}}}]`},
		{harness.ForgeGitLab, "/api/v4/projects/group%2Fexample/merge_requests",
			`[{"iid":7,"source_branch":"agent/CU-1","target_branch":"development","sha":"0ld5ha0"}]`},
	} {
		for role, writes := range map[string]bool{"writer": true, "reader": false} {
			t.Run(c.dialect+" "+role, func(t *testing.T) {
				forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.EscapedPath() {
					case c.lists:
						_, _ = io.WriteString(w, c.pull)
					case "/api/v4/projects/group%2Fexample/repository/branches/agent%2FCU-1":
						_, _ = io.WriteString(w, `{"commit":{"id":"`+head+`"}}`)
					default:
						t.Errorf("the forge got %s", r.URL.EscapedPath())
						w.WriteHeader(http.StatusTeapot)
					}
				}))
				t.Cleanup(forge.Close)
				ref := harness.RepoRef{Forge: c.dialect, ForgeURL: forge.URL, Owner: "group", Name: "example", BaseBranch: "development"}
				fenced, err := NewFencedForge(FencedForgeRun{Repo: ref, Writes: writes, Branch: branch,
					Token: func(context.Context) string { return "real-forge-token" }})
				if err != nil {
					t.Fatal(err)
				}
				gateway := httptest.NewServer(fenced)
				t.Cleanup(gateway.Close)
				ref.ForgeURL = gateway.URL
				got, err := findOpenChangeRequest(ref, "the-runs-capability", branch)
				if err != nil {
					t.Fatalf("the Run could not read back its own pull request: %v", err)
				}
				if got.Number != 7 || got.HeadSHA != head {
					t.Fatalf("read pull request %d at %q, want 7 at %q", got.Number, got.HeadSHA, head)
				}
			})
		}
	}
}
