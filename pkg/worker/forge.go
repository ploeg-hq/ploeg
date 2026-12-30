package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/githubapi"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/httpclient"
)

var (
	errUnsupportedForge = errors.New("unsupported forge dialect")
	errNotOnForge       = errors.New("not on the forge")
)

type changeRequest struct {
	URL        string
	Number     int
	HeadBranch string
	BaseBranch string
	HeadSHA    string
	Text       harness.ChangeRequestText
	fromFork   bool
}

func isRunChangeRequest(cr changeRequest, runBranch, requiredBase string) bool {
	if cr.HeadBranch != runBranch || cr.fromFork {
		return false
	}
	return requiredBase == "" || cr.BaseBranch == requiredBase
}

func differentRepository(head, base string) bool {
	return head != "" && base != "" && !strings.EqualFold(head, base)
}

const (
	forgejoPullsPageSize = 50
	forgejoPullsMaxPages = 20
)

var errTooManyOpenPullRequests = errors.New("too many open pull requests to search")

var forgeReadBackoff = []time.Duration{0, 2 * time.Second, 5 * time.Second}

func readChangeRequest(ref harness.RepoRef, token, runBranch string) (changeRequest, error) {
	var err error
	for _, wait := range forgeReadBackoff {
		time.Sleep(wait)
		var cr changeRequest
		cr, err = findOpenChangeRequest(ref, token, runBranch)
		if err == nil || errors.Is(err, errUnsupportedForge) {
			return cr, err
		}
	}
	return changeRequest{}, err
}

func findOpenChangeRequest(ref harness.RepoRef, token, runBranch string) (changeRequest, error) {
	match := func(cr changeRequest) bool { return isRunChangeRequest(cr, runBranch, ref.BaseBranch) }
	switch ref.Dialect() {
	case harness.ForgeForgejo:
		return findForgejoPullRequest(ref, token, match)
	case harness.ForgeGitLab:
		open, err := listGitLabMergeRequests(ref, token, runBranch)
		if err != nil {
			return changeRequest{}, err
		}
		for _, cr := range open {
			if match(cr) {
				return atGitLabBranchHead(ref, token, cr)
			}
		}
		return changeRequest{}, nil
	case harness.ForgeGitHub:
		return findGitHubPullRequest(ref, token, runBranch, match)
	default:
		return changeRequest{}, fmt.Errorf("%w: %q", errUnsupportedForge, ref.Forge)
	}
}

// openOntoAnotherBase is runBranch's open pull request when it targets another
// branch than ref's base: a person pointed it elsewhere, or a Run opened it
// wrongly. It is empty when there is none.
func openOntoAnotherBase(ref harness.RepoRef, token, runBranch string) (changeRequest, error) {
	if ref.BaseBranch == "" {
		return changeRequest{}, nil
	}
	anyBase := ref
	anyBase.BaseBranch = ""
	return readChangeRequest(anyBase, token, runBranch)
}

func describeOtherBase(cr changeRequest, ref harness.RepoRef) string {
	return fmt.Sprintf("pull request %d (%s) merges %s into %s, but this work is for %s",
		cr.Number, cr.URL, cr.HeadBranch, cr.BaseBranch, ref.BaseBranch)
}

const githubPullsMaxPages = 10

var githubClient = &githubapi.Client{}

func findGitHubPullRequest(ref harness.RepoRef, token, runBranch string, match func(changeRequest) bool) (changeRequest, error) {
	next := fmt.Sprintf("%s/repos/%s/%s/pulls?state=open&head=%s&per_page=100", githubapi.APIURL(ref.ForgeURL),
		url.PathEscape(ref.Owner), url.PathEscape(ref.Name), url.QueryEscape(ref.Owner+":"+runBranch))
	for page := 0; next != ""; page++ {
		if page == githubPullsMaxPages {
			return changeRequest{}, fmt.Errorf("%w: %s/%s has more than %d pages", errTooManyOpenPullRequests,
				ref.Owner, ref.Name, githubPullsMaxPages)
		}
		pulls, link, err := listGitHubPullRequestsPage(ref, token, next)
		if err != nil {
			return changeRequest{}, err
		}
		for _, cr := range pulls {
			if match(cr) {
				return cr, nil
			}
		}
		next = link
	}
	return changeRequest{}, nil
}

func listGitHubPullRequestsPage(ref harness.RepoRef, token, target string) ([]changeRequest, string, error) {
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return nil, "", err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := githubClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("%s %s: HTTP %d", req.Method, req.URL.Path, resp.StatusCode)
	}
	type branchRef struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	}
	var raw []struct {
		HTMLURL string    `json:"html_url"`
		Title   string    `json:"title"`
		Body    string    `json:"body"`
		Number  int       `json:"number"`
		Head    branchRef `json:"head"`
		Base    branchRef `json:"base"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, "", err
	}
	repoName := func(r branchRef) string {
		if r.Repo == nil {
			return ""
		}
		return r.Repo.FullName
	}
	pulls := make([]changeRequest, 0, len(raw))
	for _, p := range raw {
		baseRepo := repoName(p.Base)
		if baseRepo == "" {
			baseRepo = ref.ProjectPath()
		}
		headRepo := repoName(p.Head)
		pulls = append(pulls, changeRequest{URL: p.HTMLURL, Number: p.Number, HeadBranch: p.Head.Ref, BaseBranch: p.Base.Ref,
			HeadSHA: p.Head.SHA, Text: harness.ChangeRequestText{Title: p.Title, Description: p.Body}, fromFork: headRepo == "" || differentRepository(headRepo, baseRepo)})
	}
	return pulls, githubapi.NextLink(resp.Header), nil
}

func findForgejoPullRequest(ref harness.RepoRef, token string, match func(changeRequest) bool) (changeRequest, error) {
	seen := 0
	for page := 1; page <= forgejoPullsMaxPages; page++ {
		pulls, total, err := listForgejoPullRequestsPage(ref, token, page)
		if err != nil {
			return changeRequest{}, err
		}
		for _, cr := range pulls {
			if match(cr) {
				return cr, nil
			}
		}
		seen += len(pulls)
		if len(pulls) == 0 || (total >= 0 && seen >= total) || (total < 0 && len(pulls) < forgejoPullsPageSize) {
			return changeRequest{}, nil
		}
	}
	return changeRequest{}, fmt.Errorf("%w: %s/%s has more than %d", errTooManyOpenPullRequests,
		ref.Owner, ref.Name, forgejoPullsPageSize*forgejoPullsMaxPages)
}

func listForgejoPullRequestsPage(ref harness.RepoRef, token string, page int) (pulls []changeRequest, total int, err error) {
	req, err := http.NewRequest(http.MethodGet,
		fmt.Sprintf("%s/api/v1/repos/%s/%s/pulls?state=open&limit=%d&page=%d",
			ref.ForgeURL, ref.Owner, ref.Name, forgejoPullsPageSize, page), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "token "+token)

	type branchRef struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	}
	var raw []struct {
		HTMLURL string    `json:"html_url"`
		Title   string    `json:"title"`
		Body    string    `json:"body"`
		Number  int       `json:"number"`
		Head    branchRef `json:"head"`
		Base    branchRef `json:"base"`
	}
	repoName := func(r branchRef) string {
		if r.Repo == nil {
			return ""
		}
		return r.Repo.FullName
	}
	header, err := getJSONWithHeader(req, &raw)
	if err != nil {
		return nil, 0, err
	}
	total = -1
	if n, convErr := strconv.Atoi(header.Get("X-Total-Count")); convErr == nil && n >= 0 {
		total = n
	}
	pulls = make([]changeRequest, 0, len(raw))
	for _, p := range raw {
		baseRepo := repoName(p.Base)
		if baseRepo == "" {
			baseRepo = ref.ProjectPath()
		}
		pulls = append(pulls, changeRequest{URL: p.HTMLURL, Number: p.Number, HeadBranch: p.Head.Ref, BaseBranch: p.Base.Ref,
			HeadSHA: p.Head.SHA, Text: harness.ChangeRequestText{Title: p.Title, Description: p.Body}, fromFork: differentRepository(repoName(p.Head), baseRepo)})
	}
	return pulls, total, nil
}

func listGitLabMergeRequests(ref harness.RepoRef, token, sourceBranch string) ([]changeRequest, error) {
	req, err := http.NewRequest(http.MethodGet,
		fmt.Sprintf("%s/api/v4/projects/%s/merge_requests?state=opened&source_branch=%s&per_page=50",
			ref.ForgeURL, url.QueryEscape(ref.ProjectPath()), url.QueryEscape(sourceBranch)), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("PRIVATE-TOKEN", token)

	var merges []struct {
		WebURL          string `json:"web_url"`
		Title           string `json:"title"`
		Description     string `json:"description"`
		IID             int    `json:"iid"`
		SourceBranch    string `json:"source_branch"`
		TargetBranch    string `json:"target_branch"`
		SHA             string `json:"sha"`
		SourceProjectID int64  `json:"source_project_id"`
		TargetProjectID int64  `json:"target_project_id"`
	}
	if err := getJSON(req, &merges); err != nil {
		return nil, err
	}
	open := make([]changeRequest, 0, len(merges))
	for _, m := range merges {
		fork := m.SourceProjectID != 0 && m.TargetProjectID != 0 && m.SourceProjectID != m.TargetProjectID
		open = append(open, changeRequest{URL: m.WebURL, Number: m.IID, HeadBranch: m.SourceBranch, BaseBranch: m.TargetBranch,
			HeadSHA: m.SHA, Text: harness.ChangeRequestText{Title: m.Title, Description: m.Description}, fromFork: fork})
	}
	return open, nil
}

// atGitLabBranchHead is cr with the commit its source branch is at. GitLab
// moves a merge request's sha in a background job after a push, so for some
// seconds the merge request still names the commit before the Run's own push.
func atGitLabBranchHead(ref harness.RepoRef, token string, cr changeRequest) (changeRequest, error) {
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v4/projects/%s/repository/branches/%s",
		ref.ForgeURL, url.PathEscape(ref.ProjectPath()), url.PathEscape(cr.HeadBranch)), nil)
	if err != nil {
		return changeRequest{}, err
	}
	req.Header.Set("PRIVATE-TOKEN", token)
	var branch struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	err = getJSON(req, &branch)
	if errors.Is(err, errNotOnForge) {
		return cr, nil
	}
	if err != nil {
		return changeRequest{}, err
	}
	if branch.Commit.ID != "" {
		cr.HeadSHA = branch.Commit.ID
	}
	return cr, nil
}

func getJSON(req *http.Request, into any) error {
	_, err := getJSONWithHeader(req, into)
	return err
}

func getJSONWithHeader(req *http.Request, into any) (http.Header, error) {
	resp, err := httpclient.New(30 * time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s %s: HTTP 404: %w", req.Method, req.URL.Path, errNotOnForge)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s: HTTP %d", req.Method, req.URL.Path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return nil, err
	}
	return resp.Header, nil
}
