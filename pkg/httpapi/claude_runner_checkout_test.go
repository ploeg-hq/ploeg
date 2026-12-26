package httpapi

import (
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckoutTakesTheSessionsRefOnlyForTheRunsOwnRepository(t *testing.T) {
	for _, tool := range []string{"bash", "curl", "jq", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not available", tool)
		}
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git is not available")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend is not available")
	}
	work := t.TempDir()
	projects := filepath.Join(work, "forge")
	bare := filepath.Join(projects, "group", "sub", "fixture.git")
	gitIn(t, "", "init", "-q", "--bare", "-b", "development", bare)
	source := filepath.Join(work, "source")
	gitIn(t, "", "init", "-q", "-b", "development", source)
	for _, branch := range []string{"development", "feature"} {
		if branch != "development" {
			gitIn(t, source, "switch", "-q", "-c", branch)
		}
		if err := os.WriteFile(filepath.Join(source, "branch.txt"), []byte(branch), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(t, source, "add", ".")
		gitIn(t, source, "commit", "-q", "-m", branch)
		gitIn(t, source, "push", "-q", bare, branch)
	}

	git := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + projects, "GIT_HTTP_EXPORT_ALL=1"}}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer session-token" {
			http.Error(w, "no session token", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/api/v1/claude-sessions/run" {
			_, _ = io.WriteString(w, `{"repository":"group/sub/fixture","branch":"agent/vik-7","baseBranch":"development"}`)
			return
		}
		git.ServeHTTP(w, r)
	}))
	defer gateway.Close()

	for name, tc := range map[string]struct{ url, ref, want string }{
		"another repository and its default branch": {"https://github.com/someone/placeholder", "main", "development"},
		"another repository whose name ends alike":  {"https://github.com/someone/other-fixture.git", "feature", "development"},
		"no repository":                      {"", "main", "development"},
		"the Run's repository over HTTPS":    {"https://gitlab.example/group/sub/fixture.git", "feature", "feature"},
		"the Run's repository over SSH":      {"git@gitlab.example:group/sub/fixture.git", "feature", "feature"},
		"the Run's repository without a ref": {"https://gitlab.example/group/sub/fixture", "", "development"},
	} {
		t.Run(name, func(t *testing.T) {
			checkout := filepath.Join(t.TempDir(), "checkout")
			cmd := exec.Command(filepath.Join(repoRoot(t), "ops/claude-runner/checkout"))
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "PLOEG_URL=" + gateway.URL, "PLOEG_CREDENTIAL_GATEWAY=on",
				"CLAUDE_CODE_SESSION_ACCESS_TOKEN=session-token", "CLAUDE_RUNNER_CHECKOUT_PATH=" + checkout,
				"CLAUDE_RUNNER_REPO_URL=" + tc.url, "CLAUDE_RUNNER_REPO_REF=" + tc.ref}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("checkout failed: %v: %s", err, out)
			}
			got, err := os.ReadFile(filepath.Join(checkout, "branch.txt"))
			if err != nil || string(got) != tc.want {
				t.Fatalf("checked out %q, want %q: %v: %s", got, tc.want, err, out)
			}
			config, err := os.ReadFile(filepath.Join(checkout, ".git", "config"))
			if err != nil || strings.Contains(string(config), "session-token") {
				t.Fatalf("the checkout's git config holds the session token or cannot be read: %v", err)
			}
		})
	}
}
