package worker

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// cloneArgs builds the git clone invocation: a configured base branch is
// cloned explicitly; unset means the repo's default branch — which may be a
// stale stub, so a target should pin its base branch (VIK-589).
func cloneArgs(baseBranch, cloneURL, cloneDir string) []string {
	args := []string{"clone", "--depth", "50"}
	if baseBranch != "" {
		args = append(args, "--branch", baseBranch)
	}
	return append(args, cloneURL, cloneDir)
}

// fetchBranchArgs brings the branch under review into a clone that was made
// from the base branch.
//
// A reader used to receive none of the work it was asked to review: the clone
// above is `--depth 50 --branch <base>`, and --depth implies --single-branch,
// so the writer's branch was not in the repository at all — while the review
// prompt claimed "the repository checkout is your working directory, on branch
// <shift branch>". Fetching it as a local ref of the same name keeps the base
// present too, so a reader can diff the two.
func fetchBranchArgs(branch string) []string {
	return []string{"fetch", "--depth", "50", "origin", branch + ":" + branch}
}

func writerBranchRefspec(branch string) string {
	return "+refs/heads/" + branch + "*:refs/remotes/origin/" + branch + "*"
}

// trackWriterBranch makes a clone of the base branch also track the writer's
// own branch. The clone follows one branch only, and git refuses every
// "push --force-with-lease" to a branch it does not track, which is the push
// the delivery contract asks for. The refspec ends in a wildcard, so a plain
// "git fetch" still succeeds while the branch is not on the forge yet.
func trackWriterBranch(ctx context.Context, cloneDir, cloneURL, token, branch string) error {
	if branch == "" {
		return nil
	}
	if out, err := runGit(ctx, cloneDir, "", "", "config", "--add", "remote.origin.fetch", writerBranchRefspec(branch)); err != nil {
		return fmt.Errorf("git config remote.origin.fetch: %v: %s", err, tail(out, 400))
	}
	if out, err := runGit(ctx, cloneDir, cloneURL, token, "fetch", "--depth", "50", "origin"); err != nil {
		return fmt.Errorf("git fetch origin: %v: %s", err, tail(out, 400))
	}
	return nil
}

// moreHistory is how much history each attempt to find the commit a branch left
// its base at asks for, on top of the 50 commits both are fetched with. The last
// one asks for all of it.
var moreHistory = []string{"--deepen=500", "--deepen=5000", "--unshallow"}

var historyFetchTimeout = 5 * time.Minute

// reachForkPoint fetches history until branch and the clone's base commit share
// one, and returns what git printed when a fetch fails. Once the base branch is
// more than 50 commits ahead, a shallow clone holds no common commit: "git diff
// base...branch" fails, and "git rebase" replays the base's own commits as if the
// branch had made them. fetched are the names both have on the forge. Two
// histories that share nothing at all stay as they are.
func reachForkPoint(ctx context.Context, cloneDir, cloneURL, token, base, branch string, fetched ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, historyFetchTimeout)
	defer cancel()
	for _, more := range moreHistory {
		if !cutOffFrom(ctx, cloneDir, base, branch) {
			return nil, nil
		}
		if out, err := runGit(ctx, cloneDir, cloneURL, token, append([]string{"fetch", more, "origin"}, fetched...)...); err != nil {
			return out, err
		}
	}
	return nil, nil
}

// cutOffFrom reports whether the clone is shallow and names no common commit of
// base and branch. A branch the clone does not have is not cut off.
func cutOffFrom(ctx context.Context, cloneDir, base, branch string) bool {
	if base == "" {
		return false
	}
	if _, err := runGit(ctx, cloneDir, "", "", "rev-parse", "--verify", "--quiet", branch+"^{commit}"); err != nil {
		return false
	}
	if _, err := runGit(ctx, cloneDir, "", "", "merge-base", base, branch); err == nil {
		return false
	}
	shallow, err := runGit(ctx, cloneDir, "", "", "rev-parse", "--is-shallow-repository")
	return err == nil && strings.TrimSpace(string(shallow)) == "true"
}

func plainURL(base, owner, repo string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("invalid forge URL")
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = "/" + owner + "/" + repo + ".git"
	return u.String(), nil
}

func gitAuthenticationEnvironment(repositoryURL, token string) []string {
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	if token != "" {
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http."+repositoryURL+".extraheader", "GIT_CONFIG_VALUE_0="+forgeAuthorizationHeader(token))
	}
	return env
}

func forgeAuthorizationHeader(token string) string {
	return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(gitBasicUser(token)+":"+token))
}

const gitWaitDelay = 5 * time.Second

// testGitConfig holds `-c key=value` arguments that runGit passes before every
// Git subcommand. It stays empty outside tests.
var testGitConfig []string

func runGit(ctx context.Context, dir, repositoryURL, token string, args ...string) ([]byte, error) {
	return gitCommand(ctx, dir, repositoryURL, token, args...).CombinedOutput()
}

const repositoryFreeGitDirPattern = "ploeg-git-"

func runGitOutsideAnyRepository(ctx context.Context, repositoryURL, token string, args ...string) ([]byte, error) {
	dir, err := os.MkdirTemp("", repositoryFreeGitDirPattern)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	cmd := gitCommand(ctx, dir, repositoryURL, token, args...)
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+dir)
	return cmd.CombinedOutput()
}

func gitCommand(ctx context.Context, dir, repositoryURL, token string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", slices.Concat(testGitConfig, args)...)
	cmd.Dir = dir
	cmd.WaitDelay = gitWaitDelay
	cmd.Env = append(processEnvironment(), gitAuthenticationEnvironment(repositoryURL, token)...)
	return cmd
}

func processEnvironment() []string {
	var env []string
	for _, key := range []string{"PATH", "LANG", "LC_ALL", "TZ"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

// scrubSecrets removes forge credentials from the environment handed to a
// READING run's agent.
//
// It matches on VALUE, not on variable name, deliberately: the token reaches
// the pod as AGENT_BUILDER_TOKEN today, but any future variable carrying the
// same string would leak it just as well, and a name list silently rots. A
// writing run is returned unchanged — it has legitimate work to push.
func scrubSecrets(env []string, writes bool, secrets ...string) []string {
	if writes {
		return env
	}
	drop := map[string]bool{}
	for _, s := range secrets {
		if strings.TrimSpace(s) != "" {
			drop[s] = true
		}
	}
	if len(drop) == 0 {
		return env
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if _, val, ok := strings.Cut(kv, "="); ok && drop[val] {
			continue
		}
		out = append(out, kv)
	}
	return out
}
