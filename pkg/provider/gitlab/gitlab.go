// Package gitlab is a ForgeProvider for GitLab (self-managed or gitlab.com),
// the sibling of pkg/provider/forgejo. It does the same two things and
// deliberately no more: publish a note on a merge request, and normalize an
// inbound forge webhook. Everything GitLab-shaped stays here — no REST path,
// header name or payload field belongs outside this package (R7).
//
// Two things differ from Forgejo in ways that matter, and both are places a
// copy-paste of the Forgejo provider would be silently wrong:
//
//   - A static hook is not signed. GitLab echoes a shared secret verbatim in
//     X-Gitlab-Token; there is no HMAC over the body. That is a weaker
//     guarantee — it authenticates the sender, not the payload — so the
//     comparison is constant-time and the secret should be per-hook. A hook
//     Ploeg registers for a runtime connection (ADR-0203) names the
//     connection in its URL and, on GitLab 19 or later, carries an HMAC in
//     webhook-signature under that connection's own signing token.
//   - A merge request has two numbers. `id` is instance-global and useless in
//     a URL; `iid` is the per-project number a human sees and the only one the
//     API accepts. This package uses iid throughout.
package gitlab

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/apilimit"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/runname"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

// Provider talks to one GitLab instance as one identity.
type Provider struct {
	// BaseURL is the instance root, e.g. https://gitlab.example.com
	// (no trailing slash, no /api/v4 — this package appends it).
	BaseURL string
	// Token authenticates write-backs, sent as PRIVATE-TOKEN. A project
	// access token or bot PAT with `api` scope; commenting is not pushing, so
	// this needs no push right.
	Token string
	// TokenFor returns the token for one project, by its full path, and
	// wins over Token: a GitLab that is only a runtime forge connection
	// acts on each project with the credential of the connection its
	// runtime Work Target was granted through. Nil sends Token.
	TokenFor func(ctx context.Context, project string) (string, error)
	// Connected returns the URL and token of the runtime forge connection
	// a project's Work Target was granted through, for a GitLab that also
	// has a Token of its own: Token's account need not see that project.
	// The connection's token goes to the connection's URL alone. An empty
	// token means no connection acts on the project, and Token does.
	Connected func(ctx context.Context, project string) (baseURL, token string, err error)
	// Secret is compared against X-Gitlab-Token. Empty rejects every
	// delivery that names no runtime connection.
	Secret string
	// HookSecret returns the webhook secret of a runtime connection, for a
	// delivery whose URL names it (ADR-0203). held is false for a
	// connection Ploeg does not hold. Nil refuses every such delivery.
	HookSecret func(ctx context.Context, connection string) (secret string, held bool, err error)
	// ProofJobName is the CI job that shows a change (ADR-0217). It says
	// nothing about whether the change is right, so CommitStatus leaves it
	// out. Empty leaves no job out and starts none.
	ProofJobName string
	// Now is the clock a signed delivery's timestamp is checked against.
	Now func() time.Time
	// HC is optional; nil gets a 30s client.
	HC  *http.Client
	Log *slog.Logger
}

func (p *Provider) Name() string { return "gitlab" }

func (p *Provider) client() *http.Client {
	if p.HC != nil {
		return p.HC
	}
	return apilimit.Client("gitlab", 30*time.Second)
}

// authorize sets the request's credential: Token, or the token TokenFor or
// Connected returns for the project the request's path names.
func (p *Provider) authorize(req *http.Request) error {
	token := p.Token
	if p.TokenFor != nil {
		project, ok := ProjectOfPath(req.URL)
		if !ok {
			return fmt.Errorf("gitlab: %s names no project to authorize", req.URL.Path)
		}
		var err error
		if token, err = p.TokenFor(req.Context(), project); err != nil {
			return err
		}
	} else if p.Connected != nil {
		connected, err := p.throughConnection(req)
		if err != nil {
			return err
		}
		if connected != "" {
			token = connected
		}
	}
	if token != "" {
		req.Header.Set("PRIVATE-TOKEN", token)
	}
	return nil
}

// throughConnection sends the request to the runtime connection that acts on
// the project its path names, and returns that connection's token, or an
// empty one when none does.
func (p *Provider) throughConnection(req *http.Request) (string, error) {
	project, ok := ProjectOfPath(req.URL)
	if !ok {
		return "", nil
	}
	base, token, err := p.Connected(req.Context(), project)
	if err != nil || token == "" {
		return "", err
	}
	path := strings.TrimPrefix(req.URL.String(), strings.TrimRight(p.BaseURL, "/"))
	target, err := url.Parse(strings.TrimRight(base, "/") + path)
	if err != nil {
		return "", fmt.Errorf("gitlab: the URL of the connection that acts on %s: %w", project, err)
	}
	req.URL, req.Host = target, target.Host
	return token, nil
}

// ProjectOfPath is the project an /api/v4/projects/:id path names, unescaped.
func ProjectOfPath(u *url.URL) (string, bool) {
	_, rest, found := strings.Cut(u.EscapedPath(), "/api/v4/projects/")
	if !found {
		return "", false
	}
	escaped, _, _ := strings.Cut(rest, "/")
	project, err := url.PathUnescape(escaped)
	if err != nil || project == "" {
		return "", false
	}
	return project, true
}

func (p *Provider) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

// Comment posts a note on a merge request's conversation.
//
// repo is "owner/name" — or any depth of GitLab subgroup, e.g.
// "group/subgroup/project", which is why this validates a separator rather
// than splitting into exactly two parts the way the Forgejo provider can.
// GitLab addresses a project by URL-encoded full path, so the slashes become
// %2F and the whole path is one path segment.
//
// mr is the merge request IID, not its global id.
//
// A note carries text an agent wrote, and Ploeg's account may do more than
// the agent, so a line GitLab would run as a quick action is escaped first.
func (p *Provider) Comment(ctx context.Context, repo string, mr int, body string) error {
	if err := validRepo(repo); err != nil {
		return err
	}
	if mr <= 0 {
		return fmt.Errorf("gitlab: merge request iid must be positive, got %d", mr)
	}
	payload, err := json.Marshal(map[string]string{"body": untrusted.WithoutQuickActions(body)})
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%d/notes",
		strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), mr)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// The body carries the reason (archived project, no permission, wrong
		// iid); the token never appears in it, and it is bounded before use.
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("gitlab: note on %s!%d: HTTP %d: %s", repo, mr, resp.StatusCode, bytes.TrimSpace(snippet))
	}
	return nil
}

// note is the subset of GitLab's merge-request note object we read.
type note struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
}

// Comments lists every note on a merge request, oldest-first (GitLab's own
// order). It follows GitLab's per_page pagination to exhaustion so a marker on
// any page is returned.
func (p *Provider) Comments(ctx context.Context, repo string, mr int) ([]provider.Comment, error) {
	if err := validRepo(repo); err != nil {
		return nil, err
	}
	if mr <= 0 {
		return nil, fmt.Errorf("gitlab: merge request iid must be positive, got %d", mr)
	}
	base := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%d/notes",
		strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), mr)
	var out []provider.Comment
	for page := 1; ; page++ {
		endpoint := fmt.Sprintf("%s?per_page=%d&page=%d", base, notesPerPage, page)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		if err := p.authorize(req); err != nil {
			return nil, err
		}
		resp, err := p.client().Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return nil, fmt.Errorf("gitlab: list %s!%d notes: HTTP %d: %s", repo, mr, resp.StatusCode, bytes.TrimSpace(snippet))
		}
		var notes []note
		err = provider.DecodeAnswer(resp.Body, &notes)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("gitlab: list %s!%d notes: %w", repo, mr, err)
		}
		for _, n := range notes {
			out = append(out, provider.Comment{ID: n.ID, Body: n.Body})
		}
		if len(notes) < notesPerPage {
			return out, nil
		}
	}
}

// EditComment replaces the body of one existing note, with quick actions
// escaped as Comment does.
func (p *Provider) EditComment(ctx context.Context, repo string, mr int, id int64, body string) error {
	if err := validRepo(repo); err != nil {
		return err
	}
	if mr <= 0 {
		return fmt.Errorf("gitlab: merge request iid must be positive, got %d", mr)
	}
	if id <= 0 {
		return fmt.Errorf("gitlab: note id must be positive, got %d", id)
	}
	payload, err := json.Marshal(map[string]string{"body": untrusted.WithoutQuickActions(body)})
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%d/notes/%d",
		strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), mr, id)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("gitlab: edit note %d on %s!%d: HTTP %d: %s", id, repo, mr, resp.StatusCode, bytes.TrimSpace(snippet))
	}
	return nil
}

// notesPerPage is GitLab's maximum page size, so the common thread is one
// round-trip; the loop handles larger threads.
const notesPerPage = 100

// PullRequestState reads a merge request's lifecycle. GitLab's "locked" is a
// transient state of an open merge request.
func (p *Provider) PullRequestState(ctx context.Context, repo string, mr int) (provider.PullRequestState, error) {
	facts, err := p.PullRequestFacts(ctx, repo, mr)
	return facts.State, err
}

// landedCommit is the commit a merge put on the target branch. A project that
// fast-forwards makes no merge commit, so without a squash the merge
// request's own head is what landed.
func landedCommit(merge, squash, head string) string {
	return cmp.Or(merge, squash, head)
}

// PullRequestFacts reads a merge request's lifecycle, head and merge facts.
func (p *Provider) PullRequestFacts(ctx context.Context, repo string, mr int) (provider.PullRequestFacts, error) {
	m, err := p.PullRequestMergeability(ctx, repo, mr)
	return m.Facts, err
}

// PullRequestMergeability reads a merge request's facts, whether GitLab says
// it merges cleanly and its target branch, from one read of the merge
// request. merge_user is preferred over the deprecated merged_by. GitLab sends
// no webhook when a move of the target branch causes a conflict, so this read
// is the only way to learn of one.
func (p *Provider) PullRequestMergeability(ctx context.Context, repo string, mr int) (provider.PullRequestMergeability, error) {
	if err := validRepo(repo); err != nil {
		return provider.PullRequestMergeability{}, err
	}
	if mr <= 0 {
		return provider.PullRequestMergeability{}, fmt.Errorf("gitlab: merge request iid must be positive, got %d", mr)
	}
	endpoint := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%d",
		strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), mr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return provider.PullRequestMergeability{}, err
	}
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return provider.PullRequestMergeability{}, err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return provider.PullRequestMergeability{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return provider.PullRequestMergeability{}, fmt.Errorf("gitlab: read %s!%d: HTTP %d: %s", repo, mr, resp.StatusCode, bytes.TrimSpace(snippet))
	}
	var body struct {
		State    string `json:"state"`
		SHA      string `json:"sha"`
		DiffRefs struct {
			BaseSHA string `json:"base_sha"`
		} `json:"diff_refs"`
		TargetBranch   string `json:"target_branch"`
		MergeStatus    string `json:"merge_status"`
		DetailedStatus string `json:"detailed_merge_status"`
		HasConflicts   bool   `json:"has_conflicts"`
		MergeCommitSHA string `json:"merge_commit_sha"`
		SquashSHA      string `json:"squash_commit_sha"`
		MergedAt       string `json:"merged_at"`
		ClosedAt       string `json:"closed_at"`
		MergeUser      *struct {
			Username string `json:"username"`
		} `json:"merge_user"`
		MergedBy *struct {
			Username string `json:"username"`
		} `json:"merged_by"`
		ChangesCount   *string `json:"changes_count"`
		CreatedAt      string  `json:"created_at"`
		Draft          *bool   `json:"draft"`
		WorkInProgress *bool   `json:"work_in_progress"`
		Author         *struct {
			Username string `json:"username"`
		} `json:"author"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return provider.PullRequestMergeability{}, fmt.Errorf("gitlab: read %s!%d: %w", repo, mr, err)
	}
	facts := provider.PullRequestFacts{HeadSHA: body.SHA, BaseSHA: body.DiffRefs.BaseSHA, ChangedFiles: changesCount(body.ChangesCount),
		OpenedAt: provider.ParseForgeTime(body.CreatedAt), Draft: body.Draft}
	if facts.Draft == nil {
		facts.Draft = body.WorkInProgress
	}
	if body.Author != nil {
		facts.Author = body.Author.Username
	}
	switch body.State {
	case "merged":
		facts.State = provider.PullRequestMerged
		facts.MergeCommitSHA = landedCommit(body.MergeCommitSHA, body.SquashSHA, body.SHA)
		facts.MergedAt = provider.ParseForgeTime(body.MergedAt)
		switch {
		case body.MergeUser != nil && body.MergeUser.Username != "":
			facts.MergedBy = body.MergeUser.Username
		case body.MergedBy != nil:
			facts.MergedBy = body.MergedBy.Username
		}
	case "closed":
		facts.State = provider.PullRequestClosed
		facts.ClosedAt = provider.ParseForgeTime(body.ClosedAt)
	case "opened", "locked":
		facts.State = provider.PullRequestOpen
	default:
		return provider.PullRequestMergeability{}, fmt.Errorf("gitlab: read %s!%d: unknown state %q", repo, mr, body.State)
	}
	return provider.PullRequestMergeability{Facts: facts, Mergeable: mergesCleanly(body.MergeStatus, body.DetailedStatus, body.HasConflicts), BaseBranch: body.TargetBranch}, nil
}

// withoutCommits is the detailed merge status of a merge request whose source
// branch holds no commit the target branch lacks. GitLab says such a merge
// request has conflicts too, and no rebase can take that away.
const withoutCommits = "commits_status"

// mergesCleanly is nil while GitLab still has to compute the merge status,
// and when it refuses the merge for another reason than a conflict.
func mergesCleanly(mergeStatus, detailedStatus string, hasConflicts bool) *bool {
	clean := mergeStatus == "can_be_merged"
	if !clean && (!hasConflicts || detailedStatus == withoutCommits) {
		return nil
	}
	return &clean
}

func changesCount(raw *string) *int {
	if raw == nil {
		return nil
	}
	n, err := strconv.Atoi(*raw)
	if err != nil || n < 0 {
		return nil
	}
	return &n
}

// CommitStatus reads the latest commit statuses of sha, one per CI job or
// external check, and combines them with provider.CombineCommitStates.
// GitLab's own combined pipeline status is not used, because a commit may
// carry external statuses outside any pipeline. Every page is read, and when
// a check name repeats its newest status counts. Skipped and manual jobs are
// left out, and so is the job that only shows the change (ProofJobName). A job
// with allow_failure that ended red is reported red and does not count against
// the combined state, as in GitLab's own pipeline status. A commit whose newest pipeline failed without making a job is red, also when
// every check that reported from outside GitLab CI passed. The head of a merge
// request that no pipeline ran on takes the checks of its merged result, and so
// does one whose own pipeline made no job once the merged result ran one. A failed
// job names its page, is marked when GitLab's own side ended it, and gives way to
// the failed jobs of the child pipeline it started. A page or a job that cannot be
// read fails the whole read.
func (p *Provider) CommitStatus(ctx context.Context, repo, sha string) (provider.CommitStatus, bool, error) {
	if err := validRepo(repo); err != nil {
		return provider.CommitStatus{}, false, err
	}
	if sha == "" {
		return provider.CommitStatus{}, false, errors.New("gitlab: commit status needs a sha")
	}
	head, err := p.readCommit(ctx, repo, sha)
	if err != nil || !head.withoutPipeline && !head.unstarted {
		return head.status, head.known, err
	}
	result, err := p.mergedResult(ctx, repo, sha)
	if err != nil {
		return provider.CommitStatus{}, false, err
	}
	if result == "" {
		return head.status, head.known, nil
	}
	tested, err := p.readCommit(ctx, repo, result)
	if err != nil {
		return provider.CommitStatus{}, false, err
	}
	if !tested.known || head.unstarted && tested.unstarted {
		return head.status, head.known, nil
	}
	state, checks := tested.status.State, head.status.Checks
	if head.unstarted {
		checks = slices.DeleteFunc(checks, func(check provider.CommitCheck) bool { return check.NeverStarted })
	} else if head.known && state == provider.CommitSuccess {
		state = head.status.State
	}
	return provider.CommitStatus{SHA: sha, State: state, Checks: append(checks, tested.status.Checks...)}, true, nil
}

// commitReading is what one commit itself says about its checks.
type commitReading struct {
	status provider.CommitStatus
	known  bool
	// withoutPipeline is true when GitLab CI ran no pipeline on the commit
	// and nothing else decided against it.
	withoutPipeline bool
	// unstarted is true when the newest pipeline of the commit failed without
	// making a job, and every other check that reported on it passed.
	unstarted bool
}

func (p *Provider) readCommit(ctx context.Context, repo, sha string) (commitReading, error) {
	statuses, err := p.commitStatuses(ctx, repo, sha)
	if err != nil {
		return commitReading{}, err
	}
	latest, err := p.explainFailures(ctx, repo, latestPerCheck(statuses))
	if err != nil {
		return commitReading{}, err
	}
	out := provider.CommitStatus{SHA: sha, Checks: []provider.CommitCheck{}}
	var states []provider.CommitState
	for _, st := range latest {
		state, known := pipelineState(st.Status)
		if !known || st.Name == p.ProofJobName && st.Name != "" {
			continue
		}
		check := provider.CommitCheck{Context: st.Name, State: state, Description: st.Description,
			TargetURL: st.TargetURL, Cancelled: st.Status == "canceled", AllowedToFail: st.AllowFailure, LostByRunner: st.lostByRunner}
		out.Checks = append(out.Checks, check)
		if st.AllowFailure && state != provider.CommitPending {
			state = provider.CommitSuccess
		}
		states = append(states, state)
	}
	combined, known := provider.CombineCommitStates(states)
	if known && combined != provider.CommitSuccess {
		out.State = combined
		return commitReading{status: out, known: true}, nil
	}
	pipelines, given, err := p.commitPipelines(ctx, repo, sha)
	if err != nil {
		return commitReading{}, err
	}
	withoutPipeline := given && !slices.ContainsFunc(pipelines, fromGitLabCI) && !ranAJob(pipelines, statuses)
	unstarted, neverStarted := unstartedPipeline(pipelines, statuses)
	if neverStarted {
		out.Checks = append(out.Checks, unstarted)
		combined, known = provider.CommitFailure, true
	}
	if !known {
		return commitReading{withoutPipeline: withoutPipeline}, nil
	}
	out.State = combined
	return commitReading{status: out, known: true, withoutPipeline: withoutPipeline, unstarted: neverStarted}, nil
}

const commitStatusMaxPages = 50

type commitStatus struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Description  string `json:"description"`
	TargetURL    string `json:"target_url"`
	AllowFailure bool   `json:"allow_failure"`
	PipelineID   int64  `json:"pipeline_id"`
	lostByRunner bool
}

func (p *Provider) commitStatuses(ctx context.Context, repo, sha string) ([]commitStatus, error) {
	base := fmt.Sprintf("%s/api/v4/projects/%s/repository/commits/%s/statuses",
		strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), url.PathEscape(sha))
	var all []commitStatus
	for page := 1; page <= commitStatusMaxPages; page++ {
		batch, next, err := p.commitStatusPage(ctx, fmt.Sprintf("%s?per_page=%d&page=%d", base, notesPerPage, page))
		if err != nil {
			return nil, fmt.Errorf("gitlab: commit status %s@%s page %d: %w", repo, sha, page, err)
		}
		all = append(all, batch...)
		if !next.known && len(batch) < notesPerPage || next.known && !next.more {
			return all, nil
		}
	}
	return nil, fmt.Errorf("gitlab: commit status %s@%s: more than %d pages of statuses", repo, sha, commitStatusMaxPages)
}

type nextPage struct {
	known bool
	more  bool
}

func (p *Provider) commitStatusPage(ctx context.Context, endpoint string) ([]commitStatus, nextPage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nextPage{}, err
	}
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return nil, nextPage{}, err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return nil, nextPage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, nextPage{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(snippet))
	}
	var batch []commitStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&batch); err != nil {
		return nil, nextPage{}, err
	}
	var next nextPage
	if values, present := resp.Header["X-Next-Page"]; present {
		next.known = true
		next.more = len(values) > 0 && strings.TrimSpace(values[0]) != ""
	}
	return batch, next, nil
}

func latestPerCheck(statuses []commitStatus) []commitStatus {
	index := make(map[string]int, len(statuses))
	var latest []commitStatus
	for _, st := range statuses {
		i, seen := index[st.Name]
		if !seen {
			index[st.Name] = len(latest)
			latest = append(latest, st)
			continue
		}
		if st.ID > latest[i].ID {
			latest[i] = st
		}
	}
	return latest
}

// pipelineState reports false for a job that nobody has to wait for. Every
// status it does not name is one of a job that is not over, such as canceling
// while the job cleans up: leaving it out would make a commit whose other checks
// passed look green.
func pipelineState(s string) (provider.CommitState, bool) {
	switch s {
	case "success":
		return provider.CommitSuccess, true
	case "failed":
		return provider.CommitFailure, true
	case "canceled":
		return provider.CommitError, true
	case "manual", "skipped":
		return "", false
	}
	return provider.CommitPending, true
}

// validRepo rejects paths GitLab cannot address, before a request is spent.
func validRepo(repo string) error {
	if repo == "" || !strings.Contains(repo, "/") {
		return fmt.Errorf("gitlab: repo %q must be a project path like owner/name", repo)
	}
	for _, seg := range strings.Split(repo, "/") {
		if seg == "" {
			return fmt.Errorf("gitlab: repo %q has an empty path segment", repo)
		}
	}
	return nil
}

// hook is the tolerantly-parsed subset of a GitLab webhook body. Fields absent
// from a given event stay zero; the switch below decides what that means
// rather than the decoder.
type hook struct {
	ObjectKind string `json:"object_kind"`
	Project    struct {
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	ObjectAttributes struct {
		ID           int64  `json:"id"`
		IID          int    `json:"iid"`
		Action       string `json:"action"`
		SourceBranch string `json:"source_branch"`
		// MergeStatus is "can_be_merged", "cannot_be_merged" or "unchecked".
		MergeStatus string `json:"merge_status"`
		// Note events carry the comment body here; pipeline events carry a
		// status and a ref instead.
		Note           string     `json:"note"`
		Status         string     `json:"status"`
		Ref            string     `json:"ref"`
		SHA            string     `json:"sha"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		MergedAt       string     `json:"merged_at"`
		ClosedAt       string     `json:"closed_at"`
		LastCommit     lastCommit `json:"last_commit"`
		OldRev         string     `json:"oldrev"`
		UpdatedAt      string     `json:"updated_at"`
		FinishedAt     string     `json:"finished_at"`

		Position *notePosition `json:"position"`
	} `json:"object_attributes"`
	// Note and pipeline events nest the merge request they belong to.
	MergeRequest struct {
		IID          int        `json:"iid"`
		SourceBranch string     `json:"source_branch"`
		MergeStatus  string     `json:"merge_status"`
		LastCommit   lastCommit `json:"last_commit"`
	} `json:"merge_request"`
	User struct {
		Username string `json:"username"`
		Name     string `json:"name"`
	} `json:"user"`
	Changes   map[string]json.RawMessage `json:"changes"`
	Reviewers []hookReviewer             `json:"reviewers"`
}

type hookReviewer struct {
	Username string `json:"username"`
	State    string `json:"state"`
}

// The states GitLab gives a reviewer who submitted a review that asks for
// changes, and one who submitted comments without a verdict.
const (
	reviewerRequestedChanges = "requested_changes"
	reviewerCommented        = "reviewed"
)

// submits reports whether this delivery is its user's own review that ends in
// state. GitLab sends no review object for one: the merge request is updated
// and that reviewer's state changes.
func (h hook) submits(state string) bool {
	var reviewers struct {
		Previous []hookReviewer `json:"previous"`
		Current  []hookReviewer `json:"current"`
	}
	if raw, changed := h.Changes["reviewers"]; !changed || json.Unmarshal(raw, &reviewers) != nil {
		return false
	}
	own := hookReviewer{Username: h.User.Username, State: state}
	return slices.Contains(reviewers.Current, own) && !slices.Contains(reviewers.Previous, own)
}

// maySubmitAgain reports whether this delivery may be its user's second review
// with the same end. That reviewer's state already is what it becomes, so
// GitLab names no change at all, just as when the same person resolves a
// thread.
func (h hook) maySubmitAgain() bool {
	if h.ObjectAttributes.Action != "update" || h.ObjectAttributes.OldRev != "" {
		return false
	}
	for field := range h.Changes {
		if field != "updated_at" {
			return false
		}
	}
	return slices.ContainsFunc(h.Reviewers, func(r hookReviewer) bool {
		return r.Username == h.User.Username && (r.State == reviewerRequestedChanges || r.State == reviewerCommented)
	})
}

// projectBotUsername is the username GitLab gives the bot user of a
// project access token.
var projectBotUsername = regexp.MustCompile(`^project_[0-9]+_bot`)

// actor is the login an event is attributed to. A per-Run project access
// token's bot user carries the token's name as its display name (ADR-0203),
// so its events are attributed to that Run, which provider.RunActorPrefix
// marks as Ploeg's own. Earlier releases began the name with that prefix.
func (h hook) actor() string {
	if !projectBotUsername.MatchString(h.User.Username) {
		return h.User.Username
	}
	if run, ok := runname.OfAccount(h.User.Name); ok {
		return provider.RunActorPrefix + run
	}
	if strings.HasPrefix(h.User.Name, provider.RunActorPrefix) {
		return h.User.Name
	}
	return h.User.Username
}

// ParseWebhook authenticates the sender, then normalizes.
//
// Events Ploeg does not act on are dropped without error: a forge subscribes
// wider than the core consumes, and erroring would turn every unrelated push
// into a failed delivery that GitLab then disables the hook over.
func (p *Provider) ParseWebhook(r *http.Request) ([]provider.ForgeEvent, error) {
	body, err := provider.ReadWebhookBody(r, maxPayloadBytes)
	if err != nil {
		return nil, err
	}
	if err := p.authenticate(r, body); err != nil {
		return nil, err
	}

	var h hook
	if err := json.Unmarshal(body, &h); err != nil {
		return nil, fmt.Errorf("parse payload: %w", err)
	}

	repo := h.Project.PathWithNamespace
	if repo == "" {
		return nil, nil
	}

	switch h.ObjectKind {
	// A comment. Only notes ON a merge request are feedback on a branch;
	// notes on issues, snippets and commits are not, and they arrive on the
	// same hook.
	case "note":
		if h.MergeRequest.IID == 0 {
			return nil, nil
		}
		return []provider.ForgeEvent{{
			Kind: provider.ForgeReviewSubmitted, Repo: repo, PR: h.MergeRequest.IID,
			Branch: h.MergeRequest.SourceBranch, Body: h.ObjectAttributes.Note,
			Actor: h.actor(), Review: provider.ForgeReviewCommented, ReviewID: noteID(h.ObjectAttributes.ID), Edited: h.ObjectAttributes.Action == "update",
			Place:       h.ObjectAttributes.Position.place(),
			PullRequest: provider.PullRequestFacts{HeadSHA: h.MergeRequest.LastCommit.ID},
		}}, nil

	case "merge_request":
		iid := h.ObjectAttributes.IID
		if iid == 0 {
			return nil, nil
		}
		branch := h.ObjectAttributes.SourceBranch
		head := h.ObjectAttributes.LastCommit.ID
		switch {
		case h.ObjectAttributes.Action == "merge":
			return []provider.ForgeEvent{{Kind: provider.ForgePRMerged, Repo: repo, PR: iid, Branch: branch,
				Actor: h.actor(), PullRequest: provider.PullRequestFacts{
					State: provider.PullRequestMerged, HeadSHA: head,
					MergeCommitSHA: h.ObjectAttributes.MergeCommitSHA,
					MergedAt:       provider.ParseForgeTime(h.ObjectAttributes.MergedAt),
					MergedBy:       h.User.Username,
				}}}, nil
		case h.ObjectAttributes.Action == "close":
			return []provider.ForgeEvent{{Kind: provider.ForgePRClosed, Repo: repo, PR: iid, Branch: branch,
				Actor: h.actor(), PullRequest: provider.PullRequestFacts{
					State: provider.PullRequestClosed, HeadSHA: head,
					ClosedAt: provider.ParseForgeTime(h.ObjectAttributes.ClosedAt),
				}}}, nil
		// GitLab expresses review outcomes as MR actions rather than a review
		// object. Classifying approve-vs-reject is the follow-up's job, not
		// the parser's — the same split the Forgejo provider makes.
		case h.ObjectAttributes.Action == "approved" || h.ObjectAttributes.Action == "unapproved":
			return []provider.ForgeEvent{{
				Kind: provider.ForgeReviewSubmitted, Repo: repo, PR: iid, Branch: branch,
				Body: h.ObjectAttributes.Action, Actor: h.actor(), Review: approvalState(h.ObjectAttributes.Action),
				PullRequest: provider.PullRequestFacts{HeadSHA: head},
			}}, nil
		case h.submits(reviewerCommented):
			return []provider.ForgeEvent{{
				Kind: provider.ForgeReviewSubmitted, Repo: repo, PR: iid, Branch: branch,
				Actor: h.actor(), Review: provider.ForgeReviewCommented, Submitted: true,
				PullRequest: provider.PullRequestFacts{HeadSHA: head},
			}}, nil
		case h.submits(reviewerRequestedChanges):
			return []provider.ForgeEvent{{
				Kind: provider.ForgeReviewSubmitted, Repo: repo, PR: iid, Branch: branch,
				Actor: h.actor(), Review: provider.ForgeReviewChangesRequested,
				PullRequest: provider.PullRequestFacts{HeadSHA: head},
			}}, nil
		case h.maySubmitAgain():
			return []provider.ForgeEvent{{
				Kind: provider.ForgeReviewerUpdated, Repo: repo, PR: iid, Branch: branch,
				Actor: h.actor(), PullRequest: provider.PullRequestFacts{HeadSHA: head},
			}}, nil
		// The branch stopped being mergeable — conflicts, usually.
		case h.ObjectAttributes.MergeStatus == "cannot_be_merged":
			return []provider.ForgeEvent{{
				Kind: provider.ForgeMergeStateDirty, Repo: repo, PR: iid, Branch: branch,
				Actor: h.actor(), PullRequest: provider.PullRequestFacts{HeadSHA: head},
			}}, nil
		case h.ObjectAttributes.Action == "open" || h.ObjectAttributes.Action == "reopen":
			return []provider.ForgeEvent{{Kind: provider.ForgePROpened, Repo: repo, PR: iid, Branch: branch,
				Actor: h.actor(), PullRequest: provider.PullRequestFacts{State: provider.PullRequestOpen, HeadSHA: head}}}, nil
		case h.ObjectAttributes.Action == "update" && h.ObjectAttributes.OldRev != "":
			return []provider.ForgeEvent{{Kind: provider.ForgePRSynchronized, Repo: repo, PR: iid, Branch: branch,
				Actor: h.actor(), PullRequest: provider.PullRequestFacts{State: provider.PullRequestOpen, HeadSHA: head}}}, nil
		}
		return nil, nil

	// A failed pipeline. `merge_request` is present only for MR pipelines; a
	// branch pipeline reports PR 0, which the core reads as "no pull request
	// to route this to" rather than as merge request zero.
	case "pipeline":
		if h.ObjectAttributes.Status != "failed" {
			return nil, nil
		}
		branch := h.MergeRequest.SourceBranch
		if branch == "" {
			branch = h.ObjectAttributes.Ref
		}
		return []provider.ForgeEvent{{
			Kind: provider.ForgeCheckFailed, Repo: repo, PR: h.MergeRequest.IID,
			Branch: branch, Body: h.ObjectAttributes.Status, Actor: h.actor(),
			PullRequest: provider.PullRequestFacts{HeadSHA: p.testedHead(r.Context(), repo, h.MergeRequest.IID, h.ObjectAttributes.SHA)},
		}}, nil
	}
	return nil, nil
}

const maxPayloadBytes = 1 << 20

// IdempotencyKeyHeader carries the id GitLab keeps when it retries a webhook
// delivery, sent by GitLab 17.4 and later.
const IdempotencyKeyHeader = "Idempotency-Key"

func (p *Provider) authenticate(r *http.Request, body []byte) error {
	if connection := r.URL.Query().Get(HookConnectionParam); connection != "" {
		if p.HookSecret == nil {
			return errors.New("a delivery for a runtime connection reached a receiver that holds none")
		}
		secret, held, err := p.HookSecret(r.Context(), connection)
		switch {
		case err != nil:
			return fmt.Errorf("the connection's webhook secret could not be read: %w", err)
		case !held || secret == "":
			return errors.New("the delivery names a connection Ploeg does not hold")
		}
		return verifyHookSecret(r, body, secret, p.now())
	}
	if p.Secret == "" {
		return errors.New("no webhook secret configured; set PLOEG_GITLAB_SECRET")
	}
	got := r.Header.Get("X-Gitlab-Token")
	if subtle.ConstantTimeCompare([]byte(got), []byte(p.Secret)) != 1 {
		return errors.New("invalid webhook token")
	}
	return nil
}

func (p *Provider) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// ForApp reports whether a delivery names a runtime connection Ploeg holds,
// so the route without a static GitLab forge takes it (ADR-0203).
func (p *Provider) ForApp(r *http.Request) (bool, error) {
	connection := r.URL.Query().Get(HookConnectionParam)
	if connection == "" || p.HookSecret == nil {
		return false, nil
	}
	_, held, err := p.HookSecret(r.Context(), connection)
	return held, err
}

// DeliveryID returns GitLab's Idempotency-Key when the request carries one.
// An older GitLab sends none, and the id is then synthetic: the object kind,
// the project, the object's id with its action or status, and its updated
// time, or for a pipeline its finished time. An event without either time
// yields none and is not deduplicated.
func (p *Provider) DeliveryID(r *http.Request) string {
	if key := strings.TrimSpace(r.Header.Get(IdempotencyKeyHeader)); key != "" {
		return key
	}
	body, err := provider.ReadWebhookBody(r, maxPayloadBytes)
	if err != nil {
		return ""
	}
	var h hook
	if err := json.Unmarshal(body, &h); err != nil || h.ObjectAttributes.ID <= 0 {
		return ""
	}
	changed := h.ObjectAttributes.UpdatedAt
	if changed == "" {
		changed = h.ObjectAttributes.FinishedAt
	}
	object := fmt.Sprintf("%s %d %s%s", h.Project.PathWithNamespace, h.ObjectAttributes.ID,
		h.ObjectAttributes.Action, h.ObjectAttributes.Status)
	return provider.SyntheticDeliveryID(p.Name(), h.ObjectKind, object, changed)
}

type lastCommit struct {
	ID string `json:"id"`
}

func noteID(id int64) string {
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func approvalState(action string) provider.ForgeReviewState {
	if action == "approved" {
		return provider.ForgeReviewApproved
	}
	return ""
}

// DeleteComment removes one merge request note. A note that is already gone
// (404) counts as removed.
func (p *Provider) DeleteComment(ctx context.Context, repo string, mr int, id int64) error {
	if err := validRepo(repo); err != nil {
		return err
	}
	if mr <= 0 {
		return fmt.Errorf("gitlab: merge request iid must be positive, got %d", mr)
	}
	if id <= 0 {
		return fmt.Errorf("gitlab: note id must be positive, got %d", id)
	}
	endpoint := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%d/notes/%d",
		strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), mr, id)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("gitlab: delete note %d on %s!%d: HTTP %d: %s", id, repo, mr, resp.StatusCode, bytes.TrimSpace(snippet))
	}
	return nil
}
