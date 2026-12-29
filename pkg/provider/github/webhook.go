package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// DeliveryHeader carries GitHub's id for one webhook delivery. A redelivery
// repeats it, so ploegd deduplicates on it.
const DeliveryHeader = "X-GitHub-Delivery"

// HookTargetHeader names the App a delivery is for when its target type is
// an integration: the App id, by which its webhook secret is chosen.
const HookTargetHeader = "X-GitHub-Hook-Installation-Target-ID"

const hookTargetTypeHeader = "X-GitHub-Hook-Installation-Target-Type"

type installationHook struct {
	Action       string `json:"action"`
	Installation struct {
		ID      int64 `json:"id"`
		AppID   int64 `json:"app_id"`
		Account struct {
			ID int64 `json:"id"`
		} `json:"account"`
	} `json:"installation"`
	RepositoriesAdded   []grantRepository `json:"repositories_added"`
	RepositoriesRemoved []grantRepository `json:"repositories_removed"`
}

type grantRepository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

// grantEvent normalises an installation or installation_repositories
// delivery into a grant event (ADR-0193 section 7). appID is the App whose
// own webhook secret verified the delivery; a payload naming another App
// yields nothing.
func grantEvent(event, appID string, body []byte) ([]provider.ForgeEvent, error) {
	var h installationHook
	if err := json.Unmarshal(body, &h); err != nil {
		return nil, fmt.Errorf("parse payload: %w", err)
	}
	if h.Installation.ID == 0 {
		return nil, nil
	}
	if h.Installation.AppID != 0 && strconv.FormatInt(h.Installation.AppID, 10) != appID {
		return nil, nil
	}
	grant := &provider.GrantEvent{AppID: appID, InstallationID: strconv.FormatInt(h.Installation.ID, 10), Event: event, Action: h.Action,
		AccountID: strconv.FormatInt(h.Installation.Account.ID, 10)}
	for _, r := range h.RepositoriesAdded {
		grant.Added = append(grant.Added, r.FullName)
		grant.AddedIDs = append(grant.AddedIDs, strconv.FormatInt(r.ID, 10))
	}
	for _, r := range h.RepositoriesRemoved {
		grant.Removed = append(grant.Removed, r.FullName)
		grant.RemovedIDs = append(grant.RemovedIDs, strconv.FormatInt(r.ID, 10))
	}
	return []provider.ForgeEvent{{Kind: provider.ForgeGrantChanged, Grant: grant}}, nil
}

// heldApp returns the App id and webhook secret of a delivery for an App
// Ploeg holds: one whose target type is integration and whose target id
// AppSecret knows. ok is false for any other delivery. An error means
// Ploeg cannot tell, and the delivery must be refused rather than verified
// with the static secret.
func (p *Provider) heldApp(r *http.Request) (appID, secret string, ok bool, err error) {
	if p.AppSecret == nil || !strings.EqualFold(strings.TrimSpace(r.Header.Get(hookTargetTypeHeader)), "integration") {
		return "", "", false, nil
	}
	target := strings.TrimSpace(r.Header.Get(HookTargetHeader))
	if target == "" {
		return "", "", false, nil
	}
	secret, held, err := p.AppSecret(r.Context(), target)
	if err != nil {
		return "", "", false, fmt.Errorf("webhook secret of App %s unavailable: %w", target, err)
	}
	if !held || secret == "" {
		return "", "", false, nil
	}
	return target, secret, true, nil
}

// ForApp reports whether a delivery is for an App Ploeg holds, so a route
// without a static GitHub tracker or forge can still take it.
func (p *Provider) ForApp(r *http.Request) (bool, error) {
	_, _, ok, err := p.heldApp(r)
	return ok, err
}

// DeliveryID returns the delivery id GitHub repeats on a redelivery.
func (p *Provider) DeliveryID(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get(DeliveryHeader))
}

type hook struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	PullRequest *pullRequest `json:"pull_request"`
	Review      struct {
		ID    int64  `json:"id"`
		State string `json:"state"`
		Body  string `json:"body"`
	} `json:"review"`
	CheckRun struct {
		Name         string `json:"name"`
		Status       string `json:"status"`
		Conclusion   string `json:"conclusion"`
		HTMLURL      string `json:"html_url"`
		HeadSHA      string `json:"head_sha"`
		PullRequests []struct {
			Number int `json:"number"`
		} `json:"pull_requests"`
		CheckSuite struct {
			HeadBranch string `json:"head_branch"`
		} `json:"check_suite"`
	} `json:"check_run"`
	State       string `json:"state"`
	SHA         string `json:"sha"`
	Context     string `json:"context"`
	Description string `json:"description"`
	TargetURL   string `json:"target_url"`
	Branches    []struct {
		Name string `json:"name"`
	} `json:"branches"`
	Sender login `json:"sender"`
}

// maxPayloadBytes bounds a delivery before its signature is checked. GitHub
// sends up to 25 MiB, but not for the events Ploeg reads: the largest are an
// App installation, at about 200 bytes per repository, and a check run with
// 128 KiB of output.
const maxPayloadBytes = 2 << 20

// ParseWebhook verifies X-Hub-Signature-256 over the raw body, requires a
// delivery id, and normalizes pull_request, pull_request_review, check_run
// and status events. installation and installation_repositories become
// grant events only when the App's own webhook secret verified them; with
// the static secret they are dropped, so that secret can never change the
// connections of an App Ploeg holds. Every other event, ping included, is
// accepted and dropped. A merged or closed event is confirmed against the API when the
// provider has a credential, so a replayed delivery cannot settle a pull
// request that is open again.
func (p *Provider) ParseWebhook(r *http.Request) ([]provider.ForgeEvent, error) {
	body, err := provider.ReadWebhookBody(r, maxPayloadBytes)
	if err != nil {
		return nil, err
	}
	appID, secret, _, err := p.heldApp(r)
	if err != nil {
		return nil, err
	}
	if appID == "" {
		secret = p.Secret
	}
	if secret == "" {
		return nil, errors.New("no webhook secret configured; set PLOEG_GITHUB_FORGE_SECRET")
	}
	if !verify(secret, body, r.Header.Get("X-Hub-Signature-256")) {
		return nil, errors.New("invalid webhook signature")
	}
	if strings.TrimSpace(r.Header.Get(DeliveryHeader)) == "" {
		return nil, errors.New("webhook names no " + DeliveryHeader)
	}
	switch event := r.Header.Get("X-GitHub-Event"); event {
	case "installation", "installation_repositories":
		if appID == "" {
			return nil, nil
		}
		return grantEvent(event, appID, body)
	}
	var h hook
	if err := json.Unmarshal(body, &h); err != nil {
		return nil, fmt.Errorf("parse payload: %w", err)
	}
	repo := h.Repository.FullName
	if repo == "" {
		return nil, nil
	}
	actor := h.Sender.Login
	switch r.Header.Get("X-GitHub-Event") {
	case "pull_request":
		return p.pullRequestEvent(r, h, repo, actor)
	case "pull_request_review":
		if h.Action != "submitted" || h.PullRequest == nil || h.PullRequest.Number <= 0 {
			return nil, nil
		}
		state := reviewState(h.Review.State)
		return []provider.ForgeEvent{{Kind: provider.ForgeReviewSubmitted, Repo: repo, PR: h.PullRequest.Number,
			Branch: h.PullRequest.Head.Ref, Body: h.Review.Body, Actor: actor, Review: state, Submitted: submittedByAPerson(actor, state),
			ReviewID: reviewID(h.Review.ID), PullRequest: provider.PullRequestFacts{HeadSHA: h.PullRequest.Head.SHA}}}, nil
	case "check_run":
		run := checkRun{Status: h.CheckRun.Status, Conclusion: h.CheckRun.Conclusion}
		if state, _ := run.state(); h.Action != "completed" || state != provider.CommitFailure && state != provider.CommitError {
			return nil, nil
		}
		pr := 0
		if len(h.CheckRun.PullRequests) > 0 {
			pr = h.CheckRun.PullRequests[0].Number
		}
		return []provider.ForgeEvent{{Kind: provider.ForgeCheckFailed, Repo: repo, PR: pr, Branch: h.CheckRun.CheckSuite.HeadBranch,
			Body: detail(h.CheckRun.Name, h.CheckRun.Conclusion, h.CheckRun.HTMLURL), Actor: actor,
			PullRequest: provider.PullRequestFacts{HeadSHA: h.CheckRun.HeadSHA}}}, nil
	case "status":
		if h.State != "failure" && h.State != "error" {
			return nil, nil
		}
		branch := ""
		if len(h.Branches) > 0 {
			branch = h.Branches[0].Name
		}
		return []provider.ForgeEvent{{Kind: provider.ForgeCheckFailed, Repo: repo, Branch: branch,
			Body: detail(h.Context, h.Description, h.TargetURL), Actor: actor,
			PullRequest: provider.PullRequestFacts{HeadSHA: h.SHA}}}, nil
	}
	return nil, nil
}

func (p *Provider) pullRequestEvent(r *http.Request, h hook, repo, actor string) ([]provider.ForgeEvent, error) {
	pr := h.PullRequest
	if pr == nil || pr.Number <= 0 {
		return nil, nil
	}
	event := provider.ForgeEvent{Repo: repo, PR: pr.Number, Branch: pr.Head.Ref, Actor: actor}
	switch {
	case h.Action == "closed":
		facts, err := pr.facts()
		if err != nil {
			return nil, nil
		}
		event.Kind, event.PullRequest = provider.ForgePRClosed, facts
		if facts.State == provider.PullRequestMerged {
			event.Kind = provider.ForgePRMerged
			if facts.MergedBy == "" {
				event.PullRequest.MergedBy = actor
			}
		}
		if !p.confirmedLeftOpen(r, repo, pr.Number) {
			return nil, nil
		}
	case pr.MergeableState == "dirty":
		event.Kind = provider.ForgeMergeStateDirty
		event.PullRequest = payloadFacts(*pr, "")
	case h.Action == "opened" || h.Action == "reopened":
		event.Kind = provider.ForgePROpened
		event.PullRequest = payloadFacts(*pr, provider.PullRequestOpen)
	case h.Action == "synchronize":
		event.Kind = provider.ForgePRSynchronized
		event.PullRequest = payloadFacts(*pr, provider.PullRequestOpen)
	default:
		return nil, nil
	}
	return []provider.ForgeEvent{event}, nil
}

func (p *Provider) confirmedLeftOpen(r *http.Request, repo string, number int) bool {
	if p.Tokens == nil {
		return true
	}
	state, err := p.PullRequestState(r.Context(), repo, number)
	if err != nil {
		if p.Log != nil {
			p.Log.Warn("github: could not confirm a closed pull request; trusting the signed delivery", "repo", repo, "pr", number, "err", err)
		}
		return true
	}
	return state != provider.PullRequestOpen
}

func payloadFacts(pr pullRequest, state provider.PullRequestState) provider.PullRequestFacts {
	return provider.PullRequestFacts{State: state, HeadSHA: pr.Head.SHA, Additions: nonNegative(pr.Additions),
		Deletions: nonNegative(pr.Deletions), ChangedFiles: nonNegative(pr.ChangedFiles),
		OpenedAt: provider.ParseForgeTime(pr.CreatedAt), Author: pr.User.name(), Draft: pr.Draft}
}

func reviewState(s string) provider.ForgeReviewState {
	switch strings.ToLower(s) {
	case "approved":
		return provider.ForgeReviewApproved
	case "changes_requested":
		return provider.ForgeReviewChangesRequested
	case "commented":
		return provider.ForgeReviewCommented
	}
	return ""
}

func detail(parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " — ")
}

func verify(secret string, body []byte, header string) bool {
	sigHex, ok := strings.CutPrefix(strings.TrimSpace(header), "sha256=")
	if !ok {
		return false
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(sig, mac.Sum(nil))
}

func reviewID(id int64) string {
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}
