package forgebroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gitlabavatar"
	"github.com/ploeg-hq/ploeg/pkg/httpclient"
)

// GitLabIDPrefix marks the credential ids GitLab mints, so a Router can
// send a revocation back to it.
const GitLabIDPrefix = "gitlab:"

// GitLab access levels and scopes of a per-Run project access token
// (ADR-0203): a writing Run is a Developer that may push and use the API, a
// reading Run a Reporter that may only read.
const (
	gitLabDeveloper = 30
	gitLabReporter  = 20
)

var (
	gitLabWriterScopes = []string{"api", "write_repository"}
	gitLabReaderScopes = []string{"read_api", "read_repository"}
)

// gitLabLifetimeDays is how many UTC days after the mint a token's
// expires_at lies. GitLab stores the date and ends the token at 00:00 UTC of
// it, so a token minted on day D with D+2 lives at least 24 and at most 48
// hours; D+1 would leave a Run minted just before midnight seconds.
const gitLabLifetimeDays = 2

// gitLabQuietLifetimeDays is the lifetime under WithoutExpiryMail. GitLab
// mails a project's direct Maintainers and Owners at 01:00 UTC about every
// live project access token that expires within 60 days, so a token of two
// days is mailed about when its Run works at that hour.
const gitLabQuietLifetimeDays = 65

// A writing Run's token is retired, not deleted: rotated, with the answer
// thrown away. GitLab blocks a project access token's bot user when its last
// active token goes, and fails every pipeline that user started, so deleting
// the token of a Run that just pushed fails the CI of its own merge request.
//
// The retired token's lifetime marks it for the sweep, which deletes it once
// gitLabRetiredFor has passed. It lies beyond the 60 days before an expiry
// in which GitLab mails a project's Maintainers.
const (
	gitLabRetiredLifetimeDays = 90
	gitLabRetiredFor          = 24 * time.Hour
	// gitLabRetiredMinDays lies between the longest life a Run's token is
	// minted with and the one a retired token gets.
	gitLabRetiredMinDays = (gitLabQuietLifetimeDays + gitLabRetiredLifetimeDays) / 2
)

// GitLab mints a project access token per Run through POST
// /projects/:id/access_tokens with the token of a service account that is a
// Maintainer of the Run's project (ADR-0203). Each token reaches that one
// project, as a Developer for a writing Run and a Reporter for a reading one,
// and carries its Run in its description, so GitLab itself is the record of
// what was minted: the sweep lists the tokens of every project it knows and
// revokes those whose Run holds no Lease. GitLab ends a token at its expiry
// date by itself, which bounds a token whose revocation was lost.
//
// GitLab makes an account for every such token and names it after the token,
// so the name is what a person sees as the author of a merge request.
type GitLab struct {
	// APIURL is the instance's REST root, https://gitlab.example.com/api/v4.
	APIURL string
	// Token is the service account's personal access token, with api scope.
	// It lives only in ploegd, never in a worker pod.
	Token string
	// WithoutExpiryMail mints tokens whose expiry lies beyond the 60 days in
	// which GitLab mails the project's Maintainers. Ploeg revokes them at the
	// outcome either way; one whose revocation was lost lives longer.
	WithoutExpiryMail bool
	// Projects returns the projects the sweep lists, by id or full path, as
	// the Work Targets of the broker's connection or forge name them.
	Projects func(ctx context.Context) ([]string, error)
	Log      *slog.Logger
	HC       *http.Client
	Now      func() time.Time

	mu   sync.Mutex
	seen []string
}

func (g *GitLab) client() *http.Client {
	if g.HC != nil {
		return g.HC
	}
	return httpclient.New(30 * time.Second)
}

func (g *GitLab) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *GitLab) do(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(g.APIURL, "/")+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("PRIVATE-TOKEN", g.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &statusError{api: "gitlab", method: method, path: req.URL.Path, status: resp.StatusCode, reason: string(bytes.TrimSpace(snippet))}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func gitLabStatus(err error) int {
	var se *statusError
	if errors.As(err, &se) {
		return se.status
	}
	return 0
}

// gitLabProject is the path segment of a project: its numeric id when the
// target stored one, else its URL-encoded full path.
func gitLabProject(req MintRequest) (string, error) {
	if req.RepositoryID != "" {
		if id, err := strconv.ParseInt(req.RepositoryID, 10, 64); err != nil || id <= 0 {
			return "", fmt.Errorf("forgebroker: %q is not a GitLab project id", req.RepositoryID)
		}
		return req.RepositoryID, nil
	}
	if req.Owner == "" || req.Repo == "" {
		return "", errors.New("forgebroker: a per-run token needs a repository")
	}
	return url.PathEscape(req.Owner + "/" + req.Repo), nil
}

func gitLabTokenName(runToken string) string {
	return namePrefix + runPrefix(runToken)
}

const gitLabDescribes = "Ploeg Run "

func gitLabDescription(runToken string) string {
	return gitLabDescribes + runPrefix(runToken)
}

// run is the first 12 characters of the run token the token was minted for,
// and false for a token Ploeg did not mint. A token of a release that named
// it by the run token, or of a GitLab that keeps no description, says so in
// its name.
func (h gitLabHeld) run() (string, bool) {
	if run, ok := strings.CutPrefix(h.Description, gitLabDescribes); ok && run != "" {
		return run, true
	}
	rest, ok := strings.CutPrefix(h.Name, namePrefix)
	if !ok {
		return "", false
	}
	run, _, _ := strings.Cut(rest, "-")
	return run, run != ""
}

// gitLabExpiry is the expires_at date of a token that ends days after now.
func gitLabExpiry(now time.Time, days int) time.Time {
	d := now.UTC().AddDate(0, 0, days)
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
}

func (g *GitLab) remember(project string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.Contains(g.seen, project) {
		g.seen = append(g.seen, project)
	}
}

// Mint creates a project access token for the Run's project alone, by the
// project id a runtime target stored, else by its path. A writing Run opens a
// merge request as the token's account, so that account gets Ploeg's picture;
// one GitLab does not take leaves the Run as it is.
func (g *GitLab) Mint(ctx context.Context, req MintRequest) (Credential, error) {
	project, err := gitLabProject(req)
	if err != nil {
		return Credential{}, err
	}
	name := req.Name
	if name == "" {
		name = gitLabTokenName(req.RunToken)
	}
	cred, described, err := g.create(ctx, project, name, req)
	if err != nil {
		return Credential{}, err
	}
	if named := gitLabTokenName(req.RunToken); !described && name != named {
		_, token, _ := splitGitLabID(cred.ID)
		if err := g.do(ctx, http.MethodDelete, "/projects/"+project+"/access_tokens/"+token, nil, nil); err != nil {
			return Credential{}, err
		}
		if cred, _, err = g.create(ctx, project, named, req); err != nil {
			return Credential{}, err
		}
	}
	g.remember(project)
	if !req.Read {
		g.picture(ctx, cred)
	}
	return cred, nil
}

// create makes the token, and reports whether GitLab kept its description,
// without which the sweep finds a token by its name alone.
func (g *GitLab) create(ctx context.Context, project, name string, req MintRequest) (cred Credential, described bool, err error) {
	level, scopes := gitLabDeveloper, gitLabWriterScopes
	if req.Read {
		level, scopes = gitLabReporter, gitLabReaderScopes
	}
	days := gitLabLifetimeDays
	if g.WithoutExpiryMail {
		days = gitLabQuietLifetimeDays
	}
	expires := gitLabExpiry(g.now(), days)
	body := map[string]any{"name": name, "description": gitLabDescription(req.RunToken), "scopes": scopes,
		"access_level": level, "expires_at": expires.Format(time.DateOnly)}
	var out struct {
		gitLabHeld
		Token string `json:"token"`
	}
	if err := g.do(ctx, http.MethodPost, "/projects/"+project+"/access_tokens", body, &out); err != nil {
		if s := gitLabStatus(err); s == http.StatusBadRequest || s == http.StatusForbidden || s == http.StatusNotFound {
			return Credential{}, false, fmt.Errorf("%w: the service account must be a Maintainer of the project, its top-level group must allow project access tokens, and gitlab.com needs Premium or Ultimate for them", err)
		}
		return Credential{}, false, err
	}
	if out.Token == "" || out.ID == 0 {
		return Credential{}, false, fmt.Errorf("forgebroker: gitlab returned no token for %q", name)
	}
	if at, err := time.Parse(time.DateOnly, out.ExpiresAt); err == nil {
		expires = at.UTC()
	}
	return Credential{ID: GitLabIDPrefix + project + "/" + strconv.FormatInt(out.ID, 10), Token: out.Token, Name: name, ExpiresAt: expires},
		out.Description != "", nil
}

// gitLabPictureTimeout bounds the wait for a picture, which a claim must not
// be held up by.
const gitLabPictureTimeout = 5 * time.Second

func (g *GitLab) picture(ctx context.Context, cred Credential) {
	ctx, cancel := context.WithTimeout(ctx, gitLabPictureTimeout)
	defer cancel()
	if err := gitlabavatar.Set(ctx, g.client(), g.APIURL, cred.Token); err != nil && g.Log != nil {
		g.Log.Warn("the Run's GitLab account got no picture; the Run goes on", "account", cred.Name, "err", err)
	}
}

func splitGitLabID(id string) (project, token string, ok bool) {
	rest, ok := strings.CutPrefix(id, GitLabIDPrefix)
	if !ok {
		return "", "", false
	}
	project, token, ok = strings.Cut(rest, "/")
	return project, token, ok && project != "" && token != ""
}

// gitLabHeld is what GitLab says of a project access token.
type gitLabHeld struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Revoked     bool   `json:"revoked"`
	AccessLevel int    `json:"access_level"`
	CreatedAt   string `json:"created_at"`
	ExpiresAt   string `json:"expires_at"`
}

// retiredAt is when Ploeg retired the token, and false for one it did not.
func (h gitLabHeld) retiredAt() (time.Time, bool) {
	created, err := time.Parse(time.RFC3339, h.CreatedAt)
	if err != nil {
		return time.Time{}, false
	}
	expires, err := time.Parse(time.DateOnly, h.ExpiresAt)
	return created, err == nil && expires.Sub(created) > gitLabRetiredMinDays*24*time.Hour
}

func (h gitLabHeld) stillRunsPipelines(now time.Time) bool {
	at, retired := h.retiredAt()
	return retired && now.Sub(at) < gitLabRetiredFor
}

func (g *GitLab) retire(ctx context.Context, path string) error {
	body := map[string]any{"expires_at": gitLabExpiry(g.now(), gitLabRetiredLifetimeDays).Format(time.DateOnly)}
	return g.do(ctx, http.MethodPost, path+"/rotate", body, nil)
}

// Revoke ends the project access token cred names: a reading Run's is
// deleted, a writing Run's retired, and one GitLab cannot rotate deleted
// after all. A token GitLab no longer has is revoked already, and so is one
// it lists as revoked: rotating that would revoke the retired token too.
func (g *GitLab) Revoke(ctx context.Context, cred Credential) error {
	if cred.ID == "" {
		return nil
	}
	project, token, ok := splitGitLabID(cred.ID)
	if !ok {
		return fmt.Errorf("forgebroker: %q is not a GitLab credential id", cred.ID)
	}
	path := "/projects/" + project + "/access_tokens/" + url.PathEscape(token)
	var held gitLabHeld
	err := g.do(ctx, http.MethodGet, path, nil, &held)
	if gitLabStatus(err) == http.StatusNotFound || err == nil && held.Revoked {
		return nil
	}
	if _, retired := held.retiredAt(); held.AccessLevel >= gitLabDeveloper && !retired && g.retire(ctx, path) == nil {
		return nil
	}
	err = g.do(ctx, http.MethodDelete, path, nil, nil)
	if gitLabStatus(err) == http.StatusNotFound {
		return nil
	}
	return err
}

// RevokeByID satisfies Sweeper.
func (g *GitLab) RevokeByID(ctx context.Context, id string) error {
	return g.Revoke(ctx, Credential{ID: id})
}

type gitLabListed struct {
	project string
	gitLabHeld
}

func (g *GitLab) projects(ctx context.Context) ([]string, error) {
	var out []string
	if g.Projects != nil {
		listed, err := g.Projects(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range listed {
			if _, err := strconv.ParseInt(p, 10, 64); err != nil {
				p = url.PathEscape(p)
			}
			out = append(out, p)
		}
	}
	g.mu.Lock()
	for _, p := range g.seen {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	g.mu.Unlock()
	return out, nil
}

func (g *GitLab) listTokens(ctx context.Context, project string) ([]gitLabListed, error) {
	var all []gitLabListed
	for page := 1; ; page++ {
		var batch []gitLabHeld
		path := fmt.Sprintf("/projects/%s/access_tokens?state=active&per_page=%d&page=%d", project, sweepPageSize, page)
		if err := g.do(ctx, http.MethodGet, path, nil, &batch); err != nil {
			if gitLabStatus(err) == http.StatusNotFound {
				return all, nil
			}
			return nil, err
		}
		for _, t := range batch {
			all = append(all, gitLabListed{project: project, gitLabHeld: t})
		}
		if len(batch) < sweepPageSize {
			return all, nil
		}
	}
}

// SweepOrphans revokes every ploeg-minted project access token, on every
// project the broker knows, whose Run holds no Lease, and deletes a retired
// one after gitLabRetiredFor. It lists the tokens before it asks which Runs
// are leased. A token it did not mint is never touched; a project it cannot
// list does not stop the others.
func (g *GitLab) SweepOrphans(ctx context.Context, ended EndedRuns) (int, error) {
	projects, err := g.projects(ctx)
	if err != nil {
		return 0, err
	}
	var tokens []gitLabListed
	var errs []error
	for _, p := range projects {
		listed, err := g.listTokens(ctx, p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		tokens = append(tokens, listed...)
	}
	runs := make([]string, 0, len(tokens))
	for _, t := range tokens {
		if run, ours := t.run(); ours {
			runs = append(runs, run)
		}
	}
	orphaned, err := ended(ctx, runs)
	if err != nil {
		return 0, errors.Join(append(errs, err)...)
	}
	revoked := 0
	for _, t := range tokens {
		run, ours := t.run()
		if !ours || !slices.Contains(orphaned, run) || t.stillRunsPipelines(g.now()) {
			continue
		}
		if err := g.Revoke(ctx, Credential{ID: GitLabIDPrefix + t.project + "/" + strconv.FormatInt(t.ID, 10)}); err != nil {
			errs = append(errs, err)
			continue
		}
		revoked++
	}
	return revoked, errors.Join(errs...)
}
