package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/githubapi"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/httpclient"
)

const (
	pullRequestLookupTimeout = 30 * time.Second
	maxPullRequestAnswer     = 4 << 20
)

// ownPullRequestFence lets a Run edit and comment on one pull request only:
// the one whose head is the Run's branch in the Run's repository. The forge
// says whose head a number has, asked with the Run's own credential.
type ownPullRequestFence struct {
	repo      harness.RepoRef
	runBranch string
	token     func(context.Context) string

	mu        sync.Mutex
	confirmed map[string]bool
}

func newOwnPullRequestFence(repo harness.RepoRef, fence pushFence, tokens forgeTokenSource) *ownPullRequestFence {
	return &ownPullRequestFence{repo: repo, runBranch: strings.TrimPrefix(fence.runBranchRef, branchRefPrefix),
		token: tokens.current, confirmed: map[string]bool{}}
}

func (f *ownPullRequestFence) admit(r *http.Request, scope forgeScope) (refusalReason, error) {
	number, named := scope.writtenPullRequest(r)
	if !named {
		return "", nil
	}
	own, err := f.isOwn(r.Context(), number)
	if err != nil {
		return refusalUnverifiedPullRequest, fmt.Errorf("the forge did not say whose pull request %s is, so this Run may not change it now; try again", number)
	}
	if !own {
		return refusalOtherPullRequest, fmt.Errorf("this Run may change only the pull request of its own branch %q; number %s is not that", f.runBranch, number)
	}
	return "", nil
}

func (f *ownPullRequestFence) isOwn(ctx context.Context, number string) (bool, error) {
	f.mu.Lock()
	known := f.confirmed[number]
	f.mu.Unlock()
	if known {
		return true, nil
	}
	if f.runBranch == "" {
		return false, nil
	}
	own, err := f.askForge(ctx, number)
	if own {
		f.mu.Lock()
		f.confirmed[number] = true
		f.mu.Unlock()
	}
	return own, err
}

func (f *ownPullRequestFence) askForge(ctx context.Context, number string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.pullRequestURL(number), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	attachForgeToken(req.Header, forgeAPI, f.repo.Dialect(), f.token(ctx))
	client := httpclient.New(pullRequestLookupTimeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return false, nil
	default:
		return false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var pull pullRequestHead
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxPullRequestAnswer)).Decode(&pull); err != nil {
		return false, err
	}
	return pull.isFrom(f.runBranch), nil
}

func (f *ownPullRequestFence) pullRequestURL(number string) string {
	root := strings.TrimRight(f.repo.ForgeURL, "/")
	switch f.repo.Dialect() {
	case harness.ForgeGitLab:
		return root + "/api/v4/projects/" + url.PathEscape(f.repo.ProjectPath()) + "/merge_requests/" + number
	case harness.ForgeGitHub:
		root = githubapi.APIURL(root)
	default:
		root += "/api/v1"
	}
	return root + "/repos/" + url.PathEscape(f.repo.Owner) + "/" + url.PathEscape(f.repo.Name) + "/pulls/" + number
}

type pullRequestHead struct {
	Head          pullRequestSide `json:"head"`
	Base          pullRequestSide `json:"base"`
	SourceBranch  string          `json:"source_branch"`
	SourceProject int64           `json:"source_project_id"`
	TargetProject int64           `json:"target_project_id"`
}

type pullRequestSide struct {
	Ref  string `json:"ref"`
	Repo *struct {
		ID int64 `json:"id"`
	} `json:"repo"`
}

func (p pullRequestHead) isFrom(branch string) bool {
	if p.SourceBranch != "" {
		return p.SourceBranch == branch && p.SourceProject != 0 && p.SourceProject == p.TargetProject
	}
	return p.Head.Ref == branch && p.Head.Repo != nil && p.Base.Repo != nil &&
		p.Head.Repo.ID != 0 && p.Head.Repo.ID == p.Base.Repo.ID
}

func (s forgeScope) writtenPullRequest(r *http.Request) (string, bool) {
	if slices.Contains(readMethods, r.Method) {
		return "", false
	}
	segments, ok := s.decodedSegments(r.URL.EscapedPath())
	if !ok {
		return "", false
	}
	rest, ok := hasPrefix(segments, s.apiPrefix)
	if !ok {
		return "", false
	}
	if s.gitlab {
		rest = rest[1:]
	}
	if len(rest) < 2 {
		return "", false
	}
	return rest[1], true
}
