package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/forgebroker"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const forgeCleanupTimeout = 30 * time.Second

func (s *Server) mintForgeCredential(ctx context.Context, team string, run *store.ClaimedRun) (forgebroker.Credential, bool) {
	claim, err := s.mintConnection(ctx, run.Item.Target)
	var cred forgebroker.Credential
	if err == nil {
		cred, err = s.ForgeCreds.Mint(ctx, forgebroker.MintRequest{
			RunToken: run.RunToken, Name: s.runAccount(ctx, run.RunToken), Owner: run.Item.Target.Owner, Repo: run.Item.Target.Repo, Forge: run.Item.Target.Forge,
			Connection: claim.Connection, RepositoryID: claim.RepositoryID, Read: !run.Writes,
		})
		s.mintRefusedByGrant(ctx, run.Item.Target, claim.Connection, err)
	}
	if err != nil {
		s.Log.Error("forge credential mint failed; releasing the run",
			"team", team, "role", run.Role, "writes", run.Writes, "err", err)
		summary := "could not mint a " + credentialKind(run.Writes)
		if cause := forgebroker.MintFailure(err); cause != "" {
			summary += ": " + cause
		}
		s.releaseUncredentialedRun(ctx, run.RunToken, summary)
		return forgebroker.Credential{}, false
	}
	if cred.ID == "" {
		return cred, true
	}
	if run.Writes {
		err = s.Store.RecordForgeToken(ctx, run.RunToken, cred.ID)
	} else {
		err = s.Store.RecordReaderForgeToken(ctx, run.RunToken, cred.ID)
	}
	if err == nil {
		return cred, true
	}
	if errors.Is(err, store.ErrLeaseLost) {
		s.Log.Warn("the run lost its lease while its push credential was minted; revoking it",
			"team", team, "role", run.Role, "run", prefix12(run.RunToken))
	} else {
		s.Log.Error("could not record the push credential; revoking it and releasing the run",
			"team", team, "role", run.Role, "run", prefix12(run.RunToken), "err", err)
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgeCleanupTimeout)
	defer cancel()
	if rerr := s.ForgeCreds.Revoke(cleanup, cred); rerr != nil {
		s.Log.Error("unrecorded push credential revoke failed; the forge sweep will revoke it once the lease is gone",
			"run", prefix12(run.RunToken), "err", rerr)
	}
	if !errors.Is(err, store.ErrLeaseLost) {
		s.releaseUncredentialedRun(cleanup, run.RunToken, "could not record a "+credentialKind(run.Writes))
	}
	return forgebroker.Credential{}, false
}

// runAccount is the name the Run's own forge account gets. The Run works as
// well under the name a broker makes of its token.
func (s *Server) runAccount(ctx context.Context, runToken string) string {
	run, err := s.Store.RunName(ctx, runToken)
	if err != nil {
		s.Log.Warn("the run's forge account gets no readable name", "run", prefix12(runToken), "err", err)
		return ""
	}
	return run.Account()
}

// revokeFinishedRunCredentials revokes the forge credentials a Run kept
// when something other than its outcome report finished it. A revoke that
// fails is left to the forge sweep, which revokes every credential whose Run
// no longer runs.
func (s *Server) revokeFinishedRunCredentials(ctx context.Context, what string, ids ...string) {
	if s.ForgeCreds == nil {
		return
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgeCleanupTimeout)
		err := s.ForgeCreds.Revoke(revokeCtx, forgebroker.Credential{ID: id})
		cancel()
		if err != nil {
			s.Log.Error("forge credential revoke failed; the forge sweep will retry", "finished", what, "err", err)
		}
	}
}

// refuseSharedForgeToken decides about a writing Run that no credential was
// minted for, so its worker would push with the token its pod holds. Under
// SharedForgeToken the Run starts and the audit log records the token it
// uses; otherwise it ends stuck and refuseSharedForgeToken reports true.
func (s *Server) refuseSharedForgeToken(ctx context.Context, team, runToken string, item work.WorkItem) bool {
	if s.ForgeCreds == nil {
		return false
	}
	reason := sharedForgeTokenReason(item.Target)
	if !s.SharedForgeToken {
		s.Log.Warn("claim refused: the writing run has no push credential of its own; no run started",
			"team", team, "work_item", item.ID, "reason", reason)
		s.endClaimedRunStuck(ctx, runToken, item.ID, "no push credential of its own", reason)
		return true
	}
	if err := s.Store.RecordSharedForgeToken(ctx, runToken); err != nil {
		s.Log.Error("could not record that the run pushes with the shared forge token; releasing the run",
			"team", team, "work_item", item.ID, "run", prefix12(runToken), "err", err)
		s.releaseUncredentialedRun(ctx, runToken, "could not record the use of the shared forge token")
		return true
	}
	s.Log.Warn("the writing run pushes with the shared forge token", "team", team, "work_item", item.ID, "run", prefix12(runToken))
	return false
}

func sharedForgeTokenReason(target *work.Target) string {
	const allow = "To let such Runs push with the token every worker shares, set executor.sharedForgeToken (PLOEG_SHARED_FORGE_TOKEN), which support profile P1 excludes."
	if target == nil {
		return "Ploeg gives a writing Run a push credential for its Work Item's repository, and this Work Item names none. Connect the place it came from to a registered repository, then hand the work over again. " + allow
	}
	return "ploegd cannot mint a push credential for this Work Item's forge. Configure it to: the bot's password for Forgejo, a GitHub App for GitHub, a group service account's token for GitLab. " + allow
}

// endClaimedRunStuck ends a Run that was claimed and never handed to a
// worker, with a reason a person can act on.
func (s *Server) endClaimedRunStuck(ctx context.Context, runToken, workItem, summary, reason string) {
	res, err := s.Store.ReportOutcome(ctx, runToken, store.Report(work.OutcomeStuck, summary, reason, nil, nil, nil))
	if err != nil {
		s.Log.Error("releasing the run failed", "work_item", workItem, "err", err)
		return
	}
	if s.Engine == nil || res.ShiftID == nil {
		return
	}
	if err := s.Engine.EvaluateItem(ctx, res.WorkItemID); err != nil {
		s.Log.Error("shift evaluate failed; sweeper will repair", "shift", *res.ShiftID, "err", err)
	}
}

func credentialKind(writes bool) string {
	if writes {
		return "push credential"
	}
	return "read credential"
}

func (s *Server) releaseUncredentialedRun(ctx context.Context, runToken, summary string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgeCleanupTimeout)
	defer cancel()
	fr := string(work.FailureInfraNode)
	if _, err := s.Store.ReportOutcome(ctx, runToken,
		store.Report(work.OutcomeFailed, summary, "", nil, nil, &fr)); err != nil && !errors.Is(err, store.ErrUnknownRun) {
		s.Log.Error("releasing the run failed", "err", err)
	}
}

func prefix12(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

type forgeCredentialResponse struct {
	ForgeToken          string     `json:"forgeToken"`
	ForgeTokenExpiresAt *time.Time `json:"forgeTokenExpiresAt,omitempty"`
}

func (s *Server) handleRefreshForgeCredential(w http.ResponseWriter, r *http.Request) {
	cred, status, err := s.refreshForgeCredential(r.Context(), r.PathValue("token"))
	if status == http.StatusInternalServerError {
		s.internalError(w, err)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	resp := forgeCredentialResponse{ForgeToken: cred.Token}
	if !cred.ExpiresAt.IsZero() {
		expires := cred.ExpiresAt.UTC()
		resp.ForgeTokenExpiresAt = &expires
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) refreshForgeCredential(ctx context.Context, runToken string) (forgebroker.Credential, int, error) {
	if s.ForgeCreds == nil {
		return forgebroker.Credential{}, http.StatusConflict, errors.New("per-run forge credentials are not configured")
	}
	writes := true
	target, err := s.Store.WritingRunTarget(ctx, runToken)
	if errors.Is(err, store.ErrNotAWriter) {
		writes = false
		target, err = s.Store.ReadingRunTarget(ctx, runToken)
	}
	if err != nil {
		if errors.Is(err, store.ErrUnknownRun) {
			return forgebroker.Credential{}, http.StatusNotFound, err
		}
		return forgebroker.Credential{}, http.StatusInternalServerError, err
	}
	claim, err := s.mintConnection(ctx, &target)
	var cred forgebroker.Credential
	if err == nil {
		cred, err = s.ForgeCreds.Mint(ctx, forgebroker.MintRequest{RunToken: runToken, Name: s.runAccount(ctx, runToken), Owner: target.Owner, Repo: target.Repo, Forge: s.mintForgeID(target.Forge),
			Connection: claim.Connection, RepositoryID: claim.RepositoryID, Read: !writes})
		s.mintRefusedByGrant(ctx, &target, claim.Connection, err)
	}
	if err != nil {
		s.Log.Error("forge credential refresh failed", "run", prefix12(runToken), "writes", writes, "err", err)
		return forgebroker.Credential{}, http.StatusServiceUnavailable, errors.New("could not mint a " + credentialKind(writes))
	}
	if cred.ID == "" {
		return forgebroker.Credential{}, http.StatusConflict, errors.New("per-run forge credentials are not configured")
	}
	var previous string
	if writes {
		previous, err = s.Store.SwapForgeToken(ctx, runToken, cred.ID)
	} else {
		previous, err = s.Store.SwapReaderForgeToken(ctx, runToken, cred.ID)
	}
	if err != nil {
		s.revokeForgeCredential(ctx, runToken, cred)
		if errors.Is(err, store.ErrLeaseLost) {
			return forgebroker.Credential{}, http.StatusNotFound, err
		}
		if errors.Is(err, store.ErrUnknownRun) {
			return forgebroker.Credential{}, http.StatusNotFound, err
		}
		return forgebroker.Credential{}, http.StatusInternalServerError, err
	}
	if previous != "" && previous != cred.ID {
		s.revokeForgeCredential(ctx, runToken, forgebroker.Credential{ID: previous})
	}
	s.Log.Info("forge credential refreshed", "run", prefix12(runToken), "writes", writes, "repo", target.Owner+"/"+target.Repo)
	return cred, http.StatusOK, nil
}

func forgeDeliveryID(h http.Header) string {
	for _, name := range []string{"X-Forgejo-Delivery", "X-Gitea-Delivery"} {
		if id := h.Get(name); id != "" {
			return id
		}
	}
	return ""
}
