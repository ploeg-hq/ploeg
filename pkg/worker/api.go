package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// APIClient authenticates bootstrap claims and run-scoped control operations.
type APIClient struct {
	Base           string
	HC             *http.Client
	BootstrapToken string
	WorkerID       string
	// Harness and HarnessProfile are sent with each claim, so ploegd records
	// which harness and agent profile ran the Run (ADR-0091).
	Harness        string
	HarnessProfile string
	// HarnessVersion is sent with each claim when the worker knows it, so a
	// Run that dies before reporting still records it (ADR-0097).
	HarnessVersion string
	// Yields is sent with each claim when the worker's Harness can stop at
	// a safe point for a person (ADR-0142), so ploegd refuses a take-over of
	// a Run that cannot.
	Yields bool
	// ForgeTokenIsolation and LLMKeyIsolation are sent with each claim, so
	// ploegd hands a Run only to a worker that keeps both credentials out of
	// the harness's reach (ADR-0034).
	ForgeTokenIsolation string
	LLMKeyIsolation     string
	// WorkerVersion is this ploeg-worker's release, sent with each claim so
	// ploegd can refuse a release it does not serve (ADR-0134).
	WorkerVersion string
	controlTokens sync.Map
	capabilities  sync.Map
}

// UnsupportedWorkerVersion is ploegd's 426 answer to a claim from a worker
// release it does not serve (ADR-0134). Claiming again cannot succeed until
// ploegd or the worker is upgraded.
type UnsupportedWorkerVersion struct {
	Message      string `json:"message"`
	Ploegd       string `json:"ploegd"`
	Worker       string `json:"worker"`
	OldestWorker string `json:"oldestWorker"`
	NewestWorker string `json:"newestWorker"`
	Upgrade      string `json:"upgrade"`
}

func (u *UnsupportedWorkerVersion) Error() string {
	if u.Message == "" {
		return "ploegd does not serve this worker version (HTTP 426)"
	}
	return "ploegd does not serve this worker version: " + u.Message
}

type ClaimResponse struct {
	RunToken     string `json:"runToken"`
	ControlToken string `json:"controlToken,omitempty"`
	// CredentialGateway is true when the Run was claimed through its
	// namespace's credential gateway and ploegd holds its grant (ADR-0197).
	CredentialGateway bool `json:"credentialGateway,omitempty"`
	// TransactionToken is the Run's transaction token (ADR-0156). The worker
	// presents it instead of ControlToken, the deprecated HMAC capability,
	// and replaces it with the one each renewal answers.
	TransactionToken string    `json:"transactionToken,omitempty"`
	Deadline         time.Time `json:"deadline"`
	// ExpiresInMs is how long the Lease lasts from ploegd's answer, so the
	// worker can time it on its own clock. Zero from an older ploegd.
	ExpiresInMs int64         `json:"expiresInMs,omitempty"`
	WorkItem    work.WorkItem `json:"workItem"`
	// Shift fields, all zero on a pre-Shift claim.
	Shift  int64  `json:"shift,omitempty"`
	Role   string `json:"role,omitempty"`
	Round  int    `json:"round,omitempty"`
	Writes bool   `json:"writes,omitempty"`
	// Branch is derived by ploegd at Shift open; empty = derive it locally.
	Branch string `json:"branch,omitempty"`
	// Authorized is the USD ceiling this run's LLM credential must be minted
	// at (ADR-0012). Zero = fall back to the worker's env budget.
	Authorized float64           `json:"authorized,omitempty"`
	Briefing   []harness.Finding `json:"briefing,omitempty"`
	// MaxRounds is the most Rounds the Shift can run, fix Rounds included
	// (ADR-0133). Zero from an older ploegd or a team without a plan.
	MaxRounds int `json:"maxRounds,omitempty"`
	// ReviewFindings and Questions are the Shift's findings by id with their
	// answers, and the questions that reach this Run (ADR-0121). Absent from
	// an older ploegd.
	ReviewFindings []harness.BriefedFinding  `json:"reviewFindings,omitempty"`
	Questions      []harness.BriefedQuestion `json:"questions,omitempty"`
	// ActiveWork is the other active work in the Run's repository, rendered
	// by ploegd within its section's budget (ADR-0123, ADR-0124).
	ActiveWork string `json:"activeWork,omitempty"`
	// ForgeToken is a forge credential minted for this run alone and revoked
	// when it settles: push rights for a writer (ADR-0013 tier 2), read
	// rights for a reader (ADR-0192). Empty = use the env credential.
	ForgeToken string `json:"forgeToken,omitempty"`
	// ForgeTokenPerRun distinguishes a minted credential from the shared
	// token, which arrives in the same field. Only ploegd knows the
	// difference, so it has to say.
	ForgeTokenPerRun bool `json:"forgeTokenPerRun,omitempty"`
	// ForgeTokenExpiresAt is when the forge ends ForgeToken by itself; nil
	// for a token that lives until it is revoked.
	ForgeTokenExpiresAt *time.Time `json:"forgeTokenExpiresAt,omitempty"`
	// ForgeDialect and ForgeURL are the forge this Run acts on, resolved by
	// ploegd from the Work Target (ADR-0192). They win over
	// PLOEG_TARGET_FORGE and FORGE_URL; empty keeps those.
	ForgeDialect string `json:"forgeDialect,omitempty"`
	ForgeURL     string `json:"forgeUrl,omitempty"`
	// Attribution is who the Run's commits name (ADR-0206): the account its
	// forge credential pushes as, the person it acts for and its id. Nil
	// from an older ploegd.
	Attribution *work.Attribution `json:"attribution,omitempty"`
	// Planner selects the planner prompt (ADR-0031): the Run splits or
	// clarifies its Work Item and returns created Work Items, not code.
	Planner bool `json:"planner,omitempty"`
	// PreAuthor is true for a reading Run that no writing Run precedes in its
	// Shift. Only such a Run reviews the base branch when the Shift's branch
	// is absent; any other reader fails instead.
	PreAuthor bool `json:"preAuthor,omitempty"`
	// Context names the files people attached to the Work Item before this
	// claim. The worker downloads and verifies each before the harness runs.
	Context []harness.ContextRef `json:"context,omitempty"`
	// Model is the model resolved for the Run (ADR-0103). The worker calls it
	// instead of LLM_MODEL; empty keeps LLM_MODEL.
	Model string `json:"model,omitempty"`
	// Instructions is what a person tells the Runs of this Role, and
	// MaxMinutes how long this one may work at most (ADR-0218). Zero from an
	// older ploegd or when nobody chose them.
	Instructions string `json:"instructions,omitempty"`
	MaxMinutes   int    `json:"maxMinutes,omitempty"`
	// Board is the half of the Run's version vector ploegd recorded at the
	// claim (ADR-0124). Nil from an older ploegd: the Run then neither
	// reports its briefing nor catches up.
	Board *work.BoardVersions `json:"board,omitempty"`
	// LiveMessages is whether the agent can say something to other agents,
	// and be told something, while it works (ADR-0220). False from an older
	// ploegd.
	LiveMessages bool `json:"liveMessages,omitempty"`
	// OpenPullRequests is whether ploegd lists the other open pull requests of
	// a writing Run's repository, for the worker to fit its own beside them
	// (ADR-0226). False from an older ploegd.
	OpenPullRequests bool `json:"openPullRequests,omitempty"`
	// OpenAsDraft is whether a writing Run opens its pull request as a draft,
	// because a person has yet to choose between it and other versions of the
	// same task (ADR-0233). False from an older ploegd.
	OpenAsDraft bool `json:"openAsDraft,omitempty"`
	// Handback is set on the first writing Run of a Shift a person handed
	// back (ADR-0142): the worker checks the branch out as the person left
	// it and names the commits they added. Nil from an older ploegd.
	Handback *work.Handback `json:"handback,omitempty"`
	// FastCheck is the fast check of the Work Item's repository, sent to a
	// writing Run only (ADR-0146). Nil from an older ploegd and for a
	// repository that declares none.
	FastCheck []string `json:"fastCheck,omitempty"`
}

// Claim returns nil when the queue is empty (HTTP 204) — the empty-handed
// worker convention (backlog #49). An exhausted Shift budget answers 204 too:
// there is nothing for this pod to do, and parking the item is ploegd's job.
//
// An empty role is the pre-Shift claim.
func (a *APIClient) Claim(team, role string) (*ClaimResponse, error) {
	req := map[string]any{"team": team}
	if role != "" {
		req["role"] = role
	}
	if a.Harness != "" {
		req["harness"] = a.Harness
	}
	if a.HarnessProfile != "" {
		req["harnessProfile"] = a.HarnessProfile
	}
	if a.HarnessVersion != "" {
		req["harnessVersion"] = a.HarnessVersion
	}
	if a.Yields {
		req["yields"] = true
	}
	if a.ForgeTokenIsolation != "" {
		req["forgeTokenIsolation"] = a.ForgeTokenIsolation
	}
	if a.LLMKeyIsolation != "" {
		req["llmKeyIsolation"] = a.LLMKeyIsolation
	}
	if a.WorkerVersion != "" {
		req["workerVersion"] = a.WorkerVersion
	}
	body, _ := json.Marshal(req)
	resp, err := a.request(context.Background(), http.MethodPost, "/api/v1/claim", body, a.BootstrapToken)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil, nil
	case http.StatusOK:
		var c ClaimResponse
		if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
			return nil, err
		}
		if a.BootstrapToken != "" && c.ControlToken == "" && c.TransactionToken == "" {
			return nil, fmt.Errorf("managed claim returned no run capability")
		}
		if c.CredentialGateway && c.ControlToken != "" {
			a.capabilities.Store(c.RunToken, c.ControlToken)
		}
		if c.TransactionToken != "" {
			a.controlTokens.Store(c.RunToken, c.TransactionToken)
		} else if c.ControlToken != "" {
			a.controlTokens.Store(c.RunToken, c.ControlToken)
		}
		return &c, nil
	case http.StatusUpgradeRequired:
		refusal := &UnsupportedWorkerVersion{}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(refusal)
		return nil, refusal
	case http.StatusUnauthorized:
		return nil, errors.New("claim: HTTP 401: ploegd refused this worker's token and its log says why; it reads its worker registry at start, so restart it after adding or replacing a token")
	case http.StatusForbidden:
		reason, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("claim: HTTP 403: %s", strings.TrimSpace(string(reason)))
	default:
		return nil, fmt.Errorf("claim: HTTP %d", resp.StatusCode)
	}
}

func (c *ClaimResponse) leaseValidity() time.Duration {
	if c.ExpiresInMs > 0 {
		return time.Duration(c.ExpiresInMs) * time.Millisecond
	}
	return time.Until(c.Deadline)
}

// Renewal is ploegd's answer to a lease renewal. Gone is true when the lease
// is not ours anymore (404); Yield is true once a person asked the Run to
// yield (ADR-0142); ExpiresIn is how long the renewed Lease lasts from the
// answer, zero from an older ploegd.
type Renewal struct {
	Gone      bool
	Yield     bool
	ExpiresIn time.Duration
}

func (r Renewal) validFor(fallback time.Duration) time.Duration {
	if r.ExpiresIn > 0 {
		return r.ExpiresIn
	}
	return fallback
}

// Renew renews the Run's lease. Cancelling ctx abandons a renewal still in
// flight.
func (a *APIClient) Renew(ctx context.Context, token string) (Renewal, error) {
	resp, err := a.request(ctx, http.MethodPost, "/api/v1/runs/"+token+"/renew", nil, a.runCredential(token))
	if err != nil {
		return Renewal{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		var body struct {
			Yield            bool   `json:"yield"`
			ExpiresInMs      int64  `json:"expiresInMs"`
			TransactionToken string `json:"transactionToken"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&body)
		if body.TransactionToken != "" {
			a.controlTokens.Store(token, body.TransactionToken)
		}
		return Renewal{Yield: body.Yield, ExpiresIn: time.Duration(max(body.ExpiresInMs, 0)) * time.Millisecond}, nil
	case http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden:
		return Renewal{Gone: true}, nil
	default:
		return Renewal{}, fmt.Errorf("renew: HTTP %d", resp.StatusCode)
	}
}

func (a *APIClient) Checkpoint(token string, cp work.Checkpoint) error {
	return a.post("/api/v1/runs/"+token+"/checkpoint", cp)
}

// Transcript ships one batch of the Run's transcript (ADR-0090). An answer
// that says ploegd will not take it wraps transcript.ErrRefused.
func (a *APIClient) Transcript(ctx context.Context, runToken string, entries []transcript.Entry) error {
	body, err := json.Marshal(map[string]any{"entries": entries})
	if err != nil {
		return err
	}
	resp, err := a.request(ctx, http.MethodPost, "/api/v1/runs/"+runToken+"/transcript", body, a.runCredential(runToken))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return fmt.Errorf("transcript: HTTP %d", resp.StatusCode)
	default:
		return fmt.Errorf("transcript: HTTP %d: %w", resp.StatusCode, transcript.ErrRefused)
	}
}

// Outcome posts the full OutcomeReport (schema
// docs/contracts/outcomereport.v1.schema.json); a final checkpoint rides
// inline instead of a separate call.
//
// It returns ErrRunEnded when ploegd no longer has the Run open.
func (a *APIClient) Outcome(token string, rep harness.OutcomeReport) error {
	return a.post("/api/v1/runs/"+token+"/outcome", rep)
}

// ErrRunEnded says that ploegd ended the Run while its worker still held it: a
// person cancelled the work or took it back, or the Lease expired. ploegd has
// recorded why, so there is nothing for the worker to report.
var ErrRunEnded = errors.New("ploegd already ended this Run")

// errPloegdAway says that a request never reached ploegd, so that sending it
// again cannot do anything twice.
var errPloegdAway = errors.New("ploegd does not answer")

// ContextBundle downloads one context item with the Run's capability. It
// reads at most one byte more than the claim declared, so a longer body is
// caught by the caller's size check rather than read without bound.
func (a *APIClient) ContextBundle(ctx context.Context, runToken string, ref harness.ContextRef) ([]byte, error) {
	resp, err := a.request(ctx, http.MethodGet, "/api/v1/runs/"+runToken+"/context/"+url.PathEscape(ref.ID), nil, a.runCredential(runToken))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("context download: HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, ref.Bytes+1))
}

// remoteSession is the claude-environment adapter's view of ploegd's record
// of the session it dispatched for one Run (ADR-0084).
type remoteSession struct {
	api   *APIClient
	token string
}

func (r remoteSession) Record(_ context.Context, s harness.RemoteSession) error {
	return r.api.post("/api/v1/runs/"+r.token+"/claude-session", map[string]string{
		"environmentId": s.EnvironmentID, "sessionId": s.SessionID,
		"baseBranch": s.BaseBranch, "title": s.Title, "reference": s.Reference,
	})
}

func (r remoteSession) State(ctx context.Context) (harness.RemoteSessionState, error) {
	resp, err := r.api.request(ctx, http.MethodGet, "/api/v1/runs/"+r.token+"/claude-session", nil, r.api.runCredential(r.token))
	if err != nil {
		return harness.RemoteSessionState{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return harness.RemoteSessionState{}, fmt.Errorf("run control: HTTP %d", resp.StatusCode)
	}
	var body struct {
		ReportedAt   *time.Time `json:"reportedAt"`
		ExitReason   string     `json:"exitReason"`
		PushedCommit string     `json:"pushedCommit"`
		PullRequest  string     `json:"pullRequest"`
		FinalMessage string     `json:"finalMessage"`

		Usage *harness.Usage `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return harness.RemoteSessionState{}, err
	}
	return harness.RemoteSessionState{
		Reported: body.ReportedAt != nil, ExitReason: body.ExitReason,
		PushedCommit: body.PushedCommit, PullRequest: body.PullRequest, FinalMessage: body.FinalMessage,
		Usage: body.Usage,
	}, nil
}

func (a *APIClient) post(path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/api/v1/runs/"), "/")
	resp, err := a.request(context.Background(), http.MethodPost, path, body, a.runCredential(parts[0]))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("run control: HTTP %d: %w", resp.StatusCode, ErrRunEnded)
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("run control: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (a *APIClient) runCredential(runToken string) string {
	if token, ok := a.controlTokens.Load(runToken); ok {
		return token.(string)
	}
	return ""
}

func (a *APIClient) request(ctx context.Context, method, path string, body []byte, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.Base+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("invalid run control endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if a.WorkerID != "" {
		req.Header.Set("X-Ploeg-Worker-ID", a.WorkerID)
	}
	resp, err := a.HC.Do(req)
	if err != nil {
		var network *net.OpError
		if errors.As(err, &network) && network.Op == "dial" {
			return nil, fmt.Errorf("run control request failed: %w", errPloegdAway)
		}
		return nil, fmt.Errorf("run control request failed")
	}
	return resp, nil
}

// RefreshForgeCredential asks ploegd for a new push credential for the Run's
// repository; ploegd revokes the one it replaces.
func (a *APIClient) RefreshForgeCredential(ctx context.Context, runToken string) (string, time.Time, error) {
	resp, err := a.request(ctx, http.MethodPost, "/api/v1/runs/"+runToken+"/forge-credential", nil, a.runCredential(runToken))
	if err != nil {
		return "", time.Time{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", time.Time{}, fmt.Errorf("forge credential refresh: HTTP %d", resp.StatusCode)
	}
	var out struct {
		ForgeToken          string     `json:"forgeToken"`
		ForgeTokenExpiresAt *time.Time `json:"forgeTokenExpiresAt"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.ForgeToken == "" {
		return "", time.Time{}, fmt.Errorf("invalid forge credential response")
	}
	var expires time.Time
	if out.ForgeTokenExpiresAt != nil {
		expires = *out.ForgeTokenExpiresAt
	}
	return out.ForgeToken, expires, nil
}

func (a *APIClient) Mint(ctx context.Context, req llmbroker.MintRequest) (llmbroker.Credential, error) {
	var cred llmbroker.Credential
	resp, err := a.request(ctx, http.MethodPost, "/api/v1/runs/"+req.RunToken+"/llm/credential", nil, a.runCredential(req.RunToken))
	if err != nil {
		return cred, fmt.Errorf("%w: %w", errModelKeyUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusInternalServerError {
		return cred, fmt.Errorf("%w: managed credential issue: HTTP %d", errModelKeyUnavailable, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return cred, fmt.Errorf("managed credential issue: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&cred); err != nil {
		return cred, fmt.Errorf("invalid managed credential response")
	}
	if cred.APIKey == "" || cred.Alias == "" {
		return cred, fmt.Errorf("managed credential response is incomplete")
	}
	cred.RunToken = req.RunToken
	return cred, nil
}

func (a *APIClient) Revoke(ctx context.Context, cred llmbroker.Credential) error {
	resp, err := a.request(ctx, http.MethodPost, "/api/v1/runs/"+cred.RunToken+"/llm/block", nil, a.runCredential(cred.RunToken))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("managed credential block: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (a *APIClient) Spend(ctx context.Context, cred llmbroker.Credential) (float64, error) {
	resp, err := a.request(ctx, http.MethodGet, "/api/v1/runs/"+cred.RunToken+"/llm/spend", nil, a.runCredential(cred.RunToken))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("managed usage read: HTTP %d", resp.StatusCode)
	}
	var usage struct {
		CostUSD *float64 `json:"costUsd"`
	}
	if json.NewDecoder(resp.Body).Decode(&usage) != nil || usage.CostUSD == nil {
		return 0, fmt.Errorf("managed usage unavailable")
	}
	return *usage.CostUSD, nil
}

// Knowledge reads what the Tenant's graphs hold for the Run's own scopes
// (ADR-0087, proposed). ploegd picks the scopes; the request names only the
// Run.
func (a *APIClient) Knowledge(ctx context.Context, runToken string) (harness.KnowledgeResponse, error) {
	var out harness.KnowledgeResponse
	resp, err := a.request(ctx, http.MethodGet, "/api/v1/runs/"+runToken+"/knowledge", nil, a.runCredential(runToken))
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, &knowledgeHTTPError{status: resp.StatusCode}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return out, fmt.Errorf("knowledge: %w", err)
	}
	return out, nil
}

type knowledgeHTTPError struct{ status int }

func (e *knowledgeHTTPError) Error() string { return fmt.Sprintf("knowledge: HTTP %d", e.status) }

// errNotesOff is a ploegd that writes no Work Item Notes, or one too old to
// take them while a Run works.
var errNotesOff = errors.New("ploegd takes no notes during a Run")

// Notes sends notes the Run made while it works (ADR-0088, amended
// 2026-10-17). A key already sent changes nothing, so a retry is safe.
func (a *APIClient) Notes(ctx context.Context, runToken string, notes []harness.RunNote) error {
	body, err := json.Marshal(harness.RunNotesRequest{Notes: notes})
	if err != nil {
		return err
	}
	resp, err := a.request(ctx, http.MethodPost, "/api/v1/runs/"+runToken+"/notes", body, a.runCredential(runToken))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errNotesOff
	case resp.StatusCode >= 300:
		return fmt.Errorf("notes: HTTP %d", resp.StatusCode)
	}
	return nil
}

// errBoardOff is a ploegd that serves no board changes for the Run.
var errBoardOff = errors.New("ploegd serves no board changes")

// BoardChanges asks ploegd what changed on the board since the Run's
// briefing (ADR-0124).
func (a *APIClient) BoardChanges(ctx context.Context, runToken string, req work.BoardChangesRequest) (work.BoardChangesResponse, error) {
	var out work.BoardChangesResponse
	body, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	resp, err := a.request(ctx, http.MethodPost, "/api/v1/runs/"+runToken+"/board", body, a.runCredential(runToken))
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict:
		return out, errBoardOff
	case resp.StatusCode != http.StatusOK:
		return out, fmt.Errorf("board: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return out, fmt.Errorf("board: %w", err)
	}
	return out, nil
}

// errMessagesOff is a ploegd that carries no messages for the Run.
var errMessagesOff = errors.New("ploegd carries no messages during a Run")

// OpenPullRequests lists the open pull requests beside the one the Run works on
// (ADR-0226).
func (a *APIClient) OpenPullRequests(ctx context.Context, runToken string) (work.OpenPullRequestsResponse, error) {
	var out work.OpenPullRequestsResponse
	resp, err := a.request(ctx, http.MethodGet, "/api/v1/runs/"+runToken+"/open-pull-requests", nil, a.runCredential(runToken))
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return out, errOpenPullRequestsOff
	case resp.StatusCode != http.StatusOK:
		return out, fmt.Errorf("open pull requests: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return out, fmt.Errorf("open pull requests: %w", err)
	}
	return out, nil
}

// Messages hands ploegd what the agent said and planned since the last call,
// and answers what the agent should be told now (ADR-0220).
func (a *APIClient) Messages(ctx context.Context, runToken string, req work.RunMessagesRequest) (work.RunMessagesResponse, error) {
	var out work.RunMessagesResponse
	body, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	resp, err := a.request(ctx, http.MethodPost, "/api/v1/runs/"+runToken+"/messages", body, a.runCredential(runToken))
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict:
		return out, errMessagesOff
	case resp.StatusCode != http.StatusOK:
		return out, fmt.Errorf("messages: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return out, fmt.Errorf("messages: %w", err)
	}
	return out, nil
}
