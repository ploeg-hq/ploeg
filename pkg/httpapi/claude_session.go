package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/claudesession"
	"github.com/ploeg-hq/ploeg/pkg/forgebroker"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// ClaudeSessions enables Runs that execute as Claude Code sessions in a
// Team's self-hosted environment (ADR-0084).
type ClaudeSessions struct {
	// Verifier checks Anthropic's session token.
	Verifier SessionVerifier
	// GitUser is the forge login a minted push credential belongs to.
	GitUser string
	// ForgeURL is the forge's HTTPS base URL; the response names the push
	// remote under it so a runner never takes it from a checkout's config.
	ForgeURL string
	// SessionTimeout is how long ploegd holds a client-carried Run alive once
	// its session is recorded (ADR-0112). Zero is DefaultClaudeSessionTimeout.
	SessionTimeout time.Duration
}

// SessionVerifier is implemented by *claudesession.Verifier.
type SessionVerifier interface {
	Verify(ctx context.Context, token string) (claudesession.Claims, error)
}

type claudeSessionRequest struct {
	EnvironmentID string `json:"environmentId"`
	SessionID     string `json:"sessionId"`
	BaseBranch    string `json:"baseBranch,omitempty"`
	Title         string `json:"title,omitempty"`
	Reference     string `json:"reference,omitempty"`
}

type claudeSessionReportRequest struct {
	ExitReason   string `json:"exitReason"`
	PushedCommit string `json:"pushedCommit,omitempty"`
	PullRequest  string `json:"pullRequest,omitempty"`
	FinalMessage string `json:"finalMessage,omitempty"`
	// Usage is decoded apart from the report, so a figure Ploeg cannot read
	// never costs the Run its outcome.
	Usage json.RawMessage `json:"usage,omitempty"`
}

type claudeSessionStateResponse struct {
	EnvironmentID string     `json:"environmentId"`
	SessionID     string     `json:"sessionId"`
	ReportedAt    *time.Time `json:"reportedAt,omitempty"`
	ExitReason    string     `json:"exitReason,omitempty"`
	PushedCommit  string     `json:"pushedCommit,omitempty"`
	PullRequest   string     `json:"pullRequest,omitempty"`
	FinalMessage  string     `json:"finalMessage,omitempty"`

	Usage json.RawMessage `json:"usage,omitempty"`
}

const (
	maxSessionTextBytes  = 512
	maxFinalMessageBytes = 64 << 10
	maxSessionUsageBytes = 16 << 10
	maxSessionUsageNames = 32
)

type claudeForgeCredentialResponse struct {
	Username string `json:"username"`
	Token    string `json:"token"`
	// Branch is the only branch the Run may push: its Shift's branch.
	Branch string `json:"branch"`
	// Remote is the HTTPS URL of the Run's repository.
	Remote string `json:"remote"`
	// BaseBranch, Title and Reference let the runner open the pull request.
	BaseBranch string `json:"baseBranch"`
	Title      string `json:"title"`
	Reference  string `json:"reference"`
}

// handleRecordClaudeSession binds the calling worker's Run to the session it
// dispatched. The worker middleware has already authenticated the run token.
func (s *Server) handleRecordClaudeSession(w http.ResponseWriter, r *http.Request) {
	if s.ClaudeSessions == nil {
		http.NotFound(w, r)
		return
	}
	var req claudeSessionRequest
	if err := decodeBounded(w, r, 4<<10, &req); err != nil {
		if refuseOversizedBody(w, err) {
			return
		}
		http.Error(w, "claude session requires environmentId and sessionId", http.StatusBadRequest)
		return
	}
	session := claudesession.NormalizeSessionID(req.SessionID)
	if !strings.HasPrefix(req.EnvironmentID, "ccpool_") || session == "" {
		http.Error(w, "environmentId must be a ccpool_ id and sessionId a session_ or cse_ id", http.StatusBadRequest)
		return
	}
	if len(req.BaseBranch) > maxSessionTextBytes || len(req.Title) > maxSessionTextBytes || len(req.Reference) > maxSessionTextBytes {
		http.Error(w, "baseBranch, title and reference are limited to 512 bytes each", http.StatusBadRequest)
		return
	}
	err := s.Store.RecordClaudeSession(r.Context(), r.PathValue("token"), store.ClaudeSession{
		EnvironmentID: req.EnvironmentID, SessionID: session,
		BaseBranch: req.BaseBranch, Title: req.Title, Reference: req.Reference,
	})
	switch {
	case errors.Is(err, store.ErrClaudeSessionConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.runError(w, err)
	default:
		token := r.PathValue("token")
		if held, err := s.Store.HoldClientCarriedRun(r.Context(), token, time.Now().Add(s.ClaudeSessions.sessionTimeout())); err != nil {
			s.Log.Error("holding a client-carried run for its session failed; its client must renew", "run", prefix12(token), "err", err)
		} else if held {
			s.Log.Info("client-carried run held for its runner session", "run", prefix12(token), "timeout", s.ClaudeSessions.sessionTimeout())
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleClaudeForgeCredential exchanges a session token for a push
// credential scoped to the session's Run, minted now and recorded on its
// Lease. The credential it replaces is revoked, so a Run holds one live push
// credential however often its hook asks.
func (s *Server) handleClaudeForgeCredential(w http.ResponseWriter, r *http.Request) {
	if s.ClaudeSessions == nil {
		http.NotFound(w, r)
		return
	}
	claims, ok := s.verifyClaudeSession(w, r)
	if !ok {
		return
	}
	routine, ok := s.routineSessionCreator(w, r, claims)
	if !ok {
		return
	}
	if routine {
		s.Log.Warn("push credential refused for a routine session: only the credential gateway attaches it", "environment", claims.EnvironmentID)
		http.Error(w, "credential_gateway_mode: a routine Run's push credential is attached by the credential gateway and never handed to the runner", http.StatusForbidden)
		return
	}
	run, err := s.Store.WriterForClaudeSession(r.Context(), claims.EnvironmentID, claims.SessionID)
	switch {
	case errors.Is(err, store.ErrNotAWriter):
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	case errors.Is(err, store.ErrUnknownRun):
		http.Error(w, "no running writing run holds a lease for this session", http.StatusNotFound)
		return
	case err != nil:
		s.runError(w, err)
		return
	}
	if s.CredentialGateways.Gates(run.Team) {
		s.Log.Warn("push credential refused for a session of a gateway Team: only the credential gateway attaches it", "team", run.Team, "environment", claims.EnvironmentID)
		http.Error(w, "credential_gateway_mode: this Team's push credentials are attached by its credential gateway and never handed to the runner", http.StatusForbidden)
		return
	}
	if s.ForgeCreds == nil || run.Owner == "" || run.Repo == "" || run.Branch == "" {
		http.Error(w, "per-run push credentials are not available for this run", http.StatusConflict)
		return
	}
	forge, mintForge, refused := s.sessionForge(run.Forge)
	if refused != "" {
		s.Log.Warn("push credential exchange refused: the run's forge cannot serve a claude session",
			"team", run.Team, "role", run.Role, "run", prefix12(run.RunToken), "forge", run.Forge, "reason", refused)
		http.Error(w, "per-run push credentials are not available for this run: "+refused, http.StatusConflict)
		return
	}
	sessionTarget := work.Target{Forge: run.Forge, Owner: run.Owner, Repo: run.Repo}
	claim, err := s.mintConnection(r.Context(), &sessionTarget)
	var cred forgebroker.Credential
	if err == nil {
		cred, err = s.ForgeCreds.Mint(r.Context(), forgebroker.MintRequest{RunToken: run.RunToken, Name: s.runAccount(r.Context(), run.RunToken), Owner: run.Owner, Repo: run.Repo, Forge: mintForge, Connection: claim.Connection, RepositoryID: claim.RepositoryID})
		s.mintRefusedByGrant(r.Context(), &sessionTarget, claim.Connection, err)
	}
	if err != nil {
		s.Log.Error("forge credential mint for a claude session failed",
			"team", run.Team, "role", run.Role, "run", prefix12(run.RunToken), "err", err)
		http.Error(w, "could not mint a push credential", http.StatusServiceUnavailable)
		return
	}
	if cred.ID == "" {
		http.Error(w, "per-run push credentials are not configured; the shared credential never leaves ploegd for a runner", http.StatusConflict)
		return
	}
	previous, err := s.Store.SwapForgeToken(r.Context(), run.RunToken, cred.ID)
	if err != nil {
		s.revokeForgeCredential(r.Context(), run.RunToken, cred)
		if errors.Is(err, store.ErrLeaseLost) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		s.runError(w, err)
		return
	}
	if previous != "" && previous != cred.ID {
		s.revokeForgeCredential(r.Context(), run.RunToken, forgebroker.Credential{ID: previous})
	}
	s.Log.Info("push credential exchanged for a claude session",
		"team", run.Team, "role", run.Role, "run", prefix12(run.RunToken), "environment", claims.EnvironmentID)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, claudeForgeCredentialResponse{Username: s.sessionGitUser(forge), Token: cred.Token, Branch: run.Branch,
		BaseBranch: run.BaseBranch, Title: run.Title, Reference: run.Reference,
		Remote: strings.TrimSuffix(forge.PloegdURL, "/") + "/" + run.Owner + "/" + run.Repo + ".git"})
}

// sessionGitUser is the login a minted credential authenticates as over
// HTTPS: a GitHub App installation token takes x-access-token, any other
// forge the bot it was minted for.
func (s *Server) sessionGitUser(forge ClaimForge) string {
	if forge.Dialect == "github" {
		return "x-access-token"
	}
	return s.ClaudeSessions.GitUser
}

func (s *Server) revokeForgeCredential(ctx context.Context, runToken string, cred forgebroker.Credential) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgeCleanupTimeout)
	defer cancel()
	if err := s.ForgeCreds.Revoke(cleanup, cred); err != nil {
		s.Log.Error("push credential revoke failed; the forge sweep will revoke it once the lease is gone",
			"run", prefix12(runToken), "err", err)
	}
}

// verifyClaudeSession authenticates a request from a runner's session hook.
// It answers the request itself when it returns false.
func (s *Server) verifyClaudeSession(w http.ResponseWriter, r *http.Request) (claudesession.Claims, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		http.Error(w, "a claude session token is required", http.StatusUnauthorized)
		return claudesession.Claims{}, false
	}
	claims, err := s.ClaudeSessions.Verifier.Verify(r.Context(), token)
	if err != nil {
		s.Log.Warn("claude session token refused", "err", err)
		if errors.Is(err, claudesession.ErrInvalid) {
			http.Error(w, "claude session token refused", http.StatusUnauthorized)
		} else {
			http.Error(w, "claude session token could not be verified", http.StatusServiceUnavailable)
		}
		return claudesession.Claims{}, false
	}
	return claims, true
}

// handleClaudeSessionReport records what a runner's post-session hook
// reports once the session ended: how it ended, what it pushed, the pull
// request and Claude's final message, which carries the Run's outcome.
func (s *Server) handleClaudeSessionReport(w http.ResponseWriter, r *http.Request) {
	if s.ClaudeSessions == nil {
		http.NotFound(w, r)
		return
	}
	claims, ok := s.verifyClaudeSession(w, r)
	if !ok {
		return
	}
	if _, ok := s.routineSessionCreator(w, r, claims); !ok {
		return
	}
	var req claudeSessionReportRequest
	err := decodeBounded(w, r, maxFinalMessageBytes+maxSessionUsageBytes+8<<10, &req)
	if refuseOversizedBody(w, err) {
		return
	}
	if err != nil || req.ExitReason == "" {
		http.Error(w, "a session report requires exitReason", http.StatusBadRequest)
		return
	}
	if len(req.FinalMessage) > maxFinalMessageBytes || len(req.ExitReason) > maxSessionTextBytes ||
		len(req.PushedCommit) > maxSessionTextBytes || len(req.PullRequest) > maxSessionTextBytes {
		http.Error(w, "session report fields are too long", http.StatusBadRequest)
		return
	}
	err = s.Store.ReportClaudeSession(r.Context(), claims.EnvironmentID, claims.SessionID, store.ClaudeSessionReport{
		ExitReason: req.ExitReason, PushedCommit: req.PushedCommit, PullRequest: req.PullRequest, FinalMessage: req.FinalMessage,
		Usage: sessionUsage(req.Usage),
	})
	if err != nil {
		if errors.Is(err, store.ErrUnknownRun) {
			http.Error(w, "no running run recorded this session", http.StatusNotFound)
			return
		}
		s.runError(w, err)
		return
	}
	s.settleFromRunner(r.Context(), claims.EnvironmentID, claims.SessionID)
	w.WriteHeader(http.StatusNoContent)
}

// sessionUsage returns the token and activity figures of a runner's usage
// report, or nil when it carries none Ploeg can keep. It drops cost: the
// person's own Claude plan pays, so no amount was billed to the Run.
func sessionUsage(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || len(raw) > maxSessionUsageBytes {
		return nil
	}
	var u *harness.Usage
	if err := json.Unmarshal(raw, &u); err != nil || u == nil {
		return nil
	}
	if len(u.ModelUsage) > maxSessionUsageNames || len(u.ToolCallsByKind) > maxSessionUsageNames {
		return nil
	}
	kept := harness.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadInputTokens: u.CacheReadInputTokens, CacheCreationInputTokens: u.CacheCreationInputTokens,
		Turns: u.Turns, ToolCalls: u.ToolCalls, ToolCallsByKind: u.ToolCallsByKind}
	counts := []*int64{&u.InputTokens, &u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens, u.Turns, u.ToolCalls}
	for _, n := range u.ToolCallsByKind {
		counts = append(counts, &n)
	}
	for model, m := range u.ModelUsage {
		if kept.ModelUsage == nil {
			kept.ModelUsage = map[string]harness.ModelUsage{}
		}
		m.CostUSD, m.ContextWindowTokens = nil, nil
		kept.ModelUsage[model] = m
		counts = append(counts, m.InputTokens, m.OutputTokens, m.CacheReadInputTokens, m.CacheCreationInputTokens)
	}
	for _, n := range counts {
		if n != nil && *n < 0 {
			return nil
		}
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return nil
	}
	return out
}

// handleClaudeSessionState gives the worker its session and the runner's
// report once there is one.
func (s *Server) handleClaudeSessionState(w http.ResponseWriter, r *http.Request) {
	if s.ClaudeSessions == nil {
		http.NotFound(w, r)
		return
	}
	st, err := s.Store.ClaudeSessionFor(r.Context(), r.PathValue("token"))
	if err != nil {
		s.runError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, claudeSessionStateResponse{
		EnvironmentID: st.EnvironmentID, SessionID: st.SessionID, ReportedAt: st.ReportedAt,
		ExitReason: st.ExitReason, PushedCommit: st.PushedCommit, PullRequest: st.PullRequest, FinalMessage: st.FinalMessage,
		Usage: st.Usage,
	})
}
