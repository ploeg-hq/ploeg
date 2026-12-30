package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/claudeenv"
	"github.com/ploeg-hq/ploeg/pkg/litellm"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/taskprompt"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// clientClaimResponse is what a client needs to carry a Run with the
// person's own Claude Code (ADR-0112): the Run, what to dispatch and the Run
// credential the worker run API takes.
type clientClaimResponse struct {
	SchemaVersion string                `json:"schemaVersion"`
	Run           clientClaimRun        `json:"run"`
	Dispatch      clientClaimDispatch   `json:"dispatch"`
	Credential    clientClaimCredential `json:"credential"`
}

type clientClaimRun struct {
	ID         string `json:"id"`
	WorkItemID string `json:"workItemId"`
	ShiftID    string `json:"shiftId"`
	Team       string `json:"team"`
	Role       string `json:"role"`
	Round      int    `json:"round"`
	Writes     bool   `json:"writes"`
	ActsFor    string `json:"actsFor"`
}

type clientClaimDispatch struct {
	EnvironmentID string                `json:"environmentId"`
	Ref           string                `json:"ref"`
	Branch        string                `json:"branch"`
	BaseBranch    string                `json:"baseBranch"`
	Repository    clientClaimRepository `json:"repository"`
	Title         string                `json:"title"`
	Reference     string                `json:"reference"`
	Prompt        string                `json:"prompt"`
}

type clientClaimRepository struct {
	Forge string `json:"forge"`
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
}

type clientClaimCredential struct {
	RunToken     string `json:"runToken"`
	ControlToken string `json:"controlToken,omitempty"`
	// TransactionToken is the Run's transaction token (ADR-0156), signed
	// for WorkerID; absent when ploegd signs none.
	TransactionToken string    `json:"transactionToken,omitempty"`
	WorkerID         string    `json:"workerId,omitempty"`
	Deadline         time.Time `json:"deadline"`
}

// clientWorkerPrefix starts the worker id a client-carried Run's control
// token names.
const clientWorkerPrefix = "client:"

// handleClientClaim lets the person a Work Item's client-carried Run acts for
// claim it through their own client (ADR-0112). The Run starts as a worker's
// claim starts it; the client dispatches it with the person's own Claude
// login and then speaks the worker run API with the returned credential.
func (s *Server) handleClientClaim(w http.ResponseWriter, r *http.Request) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return
	}
	id, ok := operatorID(w, r)
	if !ok {
		return
	}
	item, sessionForge, ok := s.clientClaimable(w, r, p, id, s.clientCarriesTeam, false)
	if !ok {
		return
	}
	person := store.ActingPerson(r.Context(), actor)
	claim, ok := s.claimClientRun(w, r, p, actor, id, person, "")
	if !ok {
		return
	}
	resp, ok := s.clientClaimBody(w, r, claim, person, sessionForge, true)
	if !ok {
		return
	}
	s.Log.Info("client-carried run claimed", "team", claim.Team, "role", claim.Role, "work_item", item.ID,
		"shift", claim.ShiftID, "round", claim.Round, "consumer", p.Name)
	w.Header().Set("Cache-Control", "no-store")
	operatorJSON(w, http.StatusOK, resp)
}

// clientClaimable answers the request itself and returns false unless the
// Work Item has a Run its person may start: in the consumer's scope, on a
// Team carries says has such Roles, with a resolved repository.
func (s *Server) clientClaimable(w http.ResponseWriter, r *http.Request, p OperatorPrincipal, id int64, carries func(team string) bool, throughGateway bool) (work.WorkItem, ClaimForge, bool) {
	item, err := s.Store.WorkItem(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrWorkItemNotFound) || (err == nil && !p.AllowsTeam(item.Team)):
		operatorError(w, 404, "not_found", "The resource was not found in the consumer's scope.")
		return item, ClaimForge{}, false
	case err != nil:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not read the Work Item.", err)
		return item, ClaimForge{}, false
	}
	if s.TransactionTokens != nil && s.teamSponsor(item.Team) == "" {
		operatorError(w, 409, "team_without_sponsor", unsponsoredTeam(item.Team))
		return item, ClaimForge{}, false
	}
	if !carries(item.Team) {
		operatorError(w, 409, "no_client_run", "No Run of this Work Item waits for a client: its Team carries no Run from a client.")
		return item, ClaimForge{}, false
	}
	_, gated := s.CredentialGateways.bindingForTeam(item.Team)
	if throughGateway && !gated {
		operatorError(w, 409, "credential_gateway_required", "Routine Runs execute in the claude-runner, which may hold no credential: this Work Item's Team is bound to no credential gateway, so its Run keeps waiting (ADR-0197).")
		return item, ClaimForge{}, false
	}
	if gated && !throughGateway && s.ClaudeSessions == nil {
		operatorError(w, 409, "credential_gateway_team", "This Work Item's Team runs behind a credential gateway, and this installation accepts no Claude sessions (PLOEG_CLAUDE_ENVIRONMENTS), so nothing outside the gateway may carry its Run (ADR-0197).")
		return item, ClaimForge{}, false
	}
	if item.PreparesRepository() {
		refusePrepareUnsupported(w, item.Team, "a person's own client pushes without the worker's forge proxy, where a prepare Run's one deliverable is enforced")
		return item, ClaimForge{}, false
	}
	if item.Target == nil || !item.Target.Resolved() {
		operatorError(w, 409, "no_target", "The Work Item has no resolved repository, so a client cannot dispatch it.")
		return item, ClaimForge{}, false
	}
	var sessionForge ClaimForge
	if s.ClaudeSessions != nil {
		forge, _, refused := s.sessionForge(item.Target.Forge)
		if refused != "" {
			operatorError(w, 409, "forge_unavailable", "A client cannot carry this Run: "+refused+".")
			return item, ClaimForge{}, false
		}
		sessionForge = forge
	}
	return item, sessionForge, true
}

// claimClientRun starts the Work Item's client-carried Run for person, or
// answers the request itself with the reason it could not.
func (s *Server) claimClientRun(w http.ResponseWriter, r *http.Request, p OperatorPrincipal, actor string, id int64, person, via string) (store.ClientClaim, bool) {
	claim, err := s.Store.ClaimClientCarriedRunVia(r.Context(), id, person, operatorAuditActor(r, p, actor), via, s.LeaseTTL, s.claimLimits)
	switch {
	case err == nil:
		return claim, true
	case errors.Is(err, store.ErrWorkItemNotFound):
		operatorError(w, 404, "not_found", "The resource was not found in the consumer's scope.")
	case errors.Is(err, store.ErrNoClientRun):
		operatorError(w, 409, "no_client_run", "No Run of this Work Item waits for a client.")
	case errors.Is(err, store.ErrClientRunClaimed):
		operatorError(w, 409, "already_claimed", "The Run waiting for a client was already claimed.")
	case errors.Is(err, store.ErrRunPersonUnknown):
		operatorError(w, 409, "person_unknown", "Ploeg does not know which person this Run acts for, so nobody can claim it.")
	case errors.Is(err, store.ErrNotRunPerson):
		operatorError(w, 403, "not_your_run", "Only the person this Run acts for can claim it.")
	case errors.Is(err, store.ErrNoWork):
		operatorError(w, 409, "team_at_capacity", "The Team already runs as many Runs as its maxRunning allows.")
	case errors.Is(err, store.ErrBranchHeld):
		operatorError(w, 409, "branch_held", "Another Run is writing the pull request's branch. Claim this Run when that one has finished.")
	case errors.Is(err, store.ErrBudgetExhausted):
		operatorError(w, 409, "budget_exhausted", "The Shift's pool cannot fund another Run.")
	case errors.Is(err, store.ErrTeamSpendCapReached):
		operatorError(w, 409, "spend_cap_reached", "The claim would take the Team over its spend cap: "+err.Error()+".")
	default:
		s.Log.Error("client claim failed", "work_item", id, "err", err)
		operatorError(w, 503, "unavailable", "Ploeg could not claim the Run.")
	}
	return claim, false
}

// clientClaimBody is what a claimed client-carried Run is dispatched with:
// its prompt, environment and ref, and, with credential, the Run credential
// of the worker run API. A Run ploegd dispatches itself gets no credential.
// It answers the request itself when it returns false.
func (s *Server) clientClaimBody(w http.ResponseWriter, r *http.Request, claim store.ClientClaim, person string, sessionForge ClaimForge, credential bool) (clientClaimResponse, bool) {
	s.recordRunConfig(r.Context(), claim.RunToken, claim.Team, claim.Role, true, runHarness{Name: claudeenv.Name, Model: claim.Model})
	task := s.carriedTask(r.Context(), claim)
	spec, target, base, branchExists := task.spec, *claim.Item.Target, task.base, task.branchExists
	if s.ClaudeSessions != nil {
		spec.Repo.ForgeURL = sessionForge.PloegdURL
		spec.Limits.Time = s.ClaudeSessions.sessionTimeout()
	}
	planner := false
	if planners, ok := s.RoleCaps.(PlannerRoles); ok && !claim.Writes {
		planner = planners.IsPlanner(claim.Team, claim.Role)
	}
	resp := clientClaimResponse{
		SchemaVersion: "1.0",
		Run: clientClaimRun{ID: strconv.FormatInt(claim.RunID, 10), WorkItemID: claim.Item.ID, ShiftID: strconv.FormatInt(claim.ShiftID, 10),
			Team: claim.Team, Role: claim.Role, Round: claim.Round, Writes: claim.Writes, ActsFor: claim.ActsFor},
		Dispatch: clientClaimDispatch{
			EnvironmentID: s.OperatorConfig.TeamHarnesses[claim.Team][claim.Role].EnvironmentID,
			Ref:           task.ref, Branch: claim.Branch, BaseBranch: base,
			Repository: clientClaimRepository{Forge: target.Forge, Owner: target.Owner, Repo: target.Repo},
			Title:      claim.Item.Title, Reference: work.Reference(claim.Item),
			Prompt: taskprompt.ForRun(spec, planner, claim.Writes, "", branchExists) +
				claudeenv.SessionContract(spec, base),
		},
	}
	if !credential {
		return resp, true
	}
	resp.Credential = clientClaimCredential{RunToken: claim.RunToken, Deadline: claim.Deadline}
	if a := s.WorkerSecurity; a != nil && !(a.AllowLegacy && s.LLMControl == nil) {
		resp.Credential.WorkerID = clientWorkerPrefix + person
		if !a.RetireHMAC {
			resp.Credential.ControlToken = a.sign(workerCapability{Audience: "ploeg-worker-run", RunToken: claim.RunToken, WorkerID: resp.Credential.WorkerID,
				Team: claim.Team, Role: claim.Role, Expires: time.Now().Add(24 * time.Hour).Unix()})
		}
		if s.TransactionTokens != nil {
			token, _, err := s.issueTransactionToken(r.Context(), claim.RunToken, resp.Credential.WorkerID)
			if err != nil {
				s.Log.Error("client-carried run got no transaction token", "work_item", claim.Item.ID, "err", err)
				operatorError(w, 503, "unavailable", "Ploeg could not sign the Run's transaction token.")
				return resp, false
			}
			resp.Credential.TransactionToken = token
		}
	}
	return resp, true
}

// carriedTask is what a person's own client works on for a claimed Run,
// briefed as a worker's Run is.
type carriedTask struct {
	spec harness.TaskSpec
	// base is the branch the pull request targets and ref the one the work
	// starts from: the Shift's own branch once an earlier Round wrote it.
	base, ref    string
	branchExists bool
}

func (s *Server) carriedTask(ctx context.Context, claim store.ClientClaim) carriedTask {
	s.forgetCommentsTakenBack(ctx, &claim.ClaimedRun)
	s.recordBoardClaim(ctx, claim.RunToken)
	briefing, findings, questions := s.runBriefing(ctx, &claim.ClaimedRun)
	if claim.Role != "ask" {
		briefing = append(briefing, s.operatorNotesBriefing(ctx, claim.Item.ID, claim.RunToken, claim.Round)...)
	}
	target := *claim.Item.Target
	task := carriedTask{base: cmp.Or(target.BaseBranch, "main"), branchExists: claim.BranchExists || claim.Item.ReadsOnly(),
		spec: harness.TaskSpec{
			WorkItem: claim.Item, Role: claim.Role, Branch: claim.Branch, TraceID: litellm.Alias(claim.RunToken),
			Repo:     harness.RepoRef{Forge: target.Forge, Owner: target.Owner, Name: target.Repo, BaseBranch: target.BaseBranch},
			Briefing: briefing, ReviewFindings: findings, Questions: questions,
			ActiveWork:   s.activeWork(ctx, claim.Item.ID),
			OpensDraft:   s.awaitsChoice(ctx, claim.Item.ID),
			Instructions: claim.Choice.Instructions,
			Limits:       harness.RunLimits{Round: claim.Round, MaxRounds: s.maxRounds(claim.Team)},
		}}
	task.ref = task.base
	if task.branchExists && claim.Branch != "" {
		task.ref = claim.Branch
	}
	return task
}

// clientCarriesTeam reports whether any Role of the team has its Runs carried
// by the person's own client (ADR-0112).
func (s *Server) clientCarriesTeam(team string) bool {
	for _, h := range s.OperatorConfig.TeamHarnesses[team] {
		if h.ClientCarried() {
			return true
		}
	}
	return false
}

func (s *Server) claimLimits(team, role string) (float64, int) {
	cap := 0.0
	if s.RoleCaps != nil {
		cap = s.RoleCaps.RoleCap(team, role)
	}
	return cap, s.maxRunning(team)
}

// DefaultClaudeSessionTimeout bounds how long ploegd holds a client-carried
// Run once its runner session is recorded, as PLOEG_HARNESS_TIMEOUT bounds a
// worker's harness.
const DefaultClaudeSessionTimeout = 100 * time.Minute

func (c *ClaudeSessions) sessionTimeout() time.Duration {
	if c.SessionTimeout > 0 {
		return c.SessionTimeout
	}
	return DefaultClaudeSessionTimeout
}

// settleFromRunner finishes the client-carried Run a runner reported its
// session for, as a worker finishes a claude-environment Run from the same
// report, so the Run no longer needs its client (ADR-0112). A session of a
// Run a worker carries is left to that worker.
func (s *Server) settleFromRunner(ctx context.Context, environmentID, sessionID string) {
	run, found, err := s.Store.ClientCarriedSessionRun(ctx, environmentID, sessionID)
	if err != nil {
		s.Log.Error("reading the client-carried run of a session failed; the run ends at its deadline", "err", err)
		return
	}
	if !found {
		return
	}
	state, err := s.Store.ClaudeSessionFor(ctx, run.RunToken)
	if err != nil {
		s.Log.Error("reading the session report failed; the run ends at its deadline", "run", prefix12(run.RunToken), "err", err)
		return
	}
	report := runnerOutcome(run, harness.RemoteSessionState{Reported: state.ReportedAt != nil, ExitReason: state.ExitReason,
		PushedCommit: state.PushedCommit, PullRequest: state.PullRequest, FinalMessage: state.FinalMessage})
	report.Usage = nil
	if len(state.Usage) > 0 {
		if err := json.Unmarshal(state.Usage, &report.Usage); err != nil {
			s.Log.Warn("reading the session's usage failed; the run records none", "run", prefix12(run.RunToken), "err", err)
			report.Usage = nil
		}
	}
	if err := validateOutcomeReport(report); err != nil {
		report = harness.OutcomeReport{Usage: report.Usage, Outcome: work.OutcomeStuck, Summary: "the session's final message carried an outcome Ploeg refuses",
			StuckReason: err.Error(), Links: report.Links}
	}
	if err := s.applyOutcome(ctx, run.RunToken, report); err != nil {
		s.Log.Error("settling a client-carried run from its runner failed; the run ends at its deadline", "run", prefix12(run.RunToken), "err", err)
		return
	}
	s.Log.Info("client-carried run settled from its runner's report", "run", prefix12(run.RunToken), "outcome", report.Outcome)
}

// runnerOutcome is the Outcome Report of a client-carried Run from what its
// runner reported, following the worker's resolution of a claude-environment
// Run: the pull request the runner names decides delivery, Claude's final
// message carries the rest, and a session that ended mid-turn failed.
func runnerOutcome(run store.ClientSessionRun, state harness.RemoteSessionState) harness.OutcomeReport {
	box, _ := claudeenv.FinalMessageReport(state.FinalMessage)
	resolved := func(r harness.OutcomeReport) harness.OutcomeReport {
		return harness.MergeDropBox(r, box)
	}
	pr := state.PullRequest
	prExisted := pr != "" && slices.Contains(run.PriorLinks, pr)
	var links []string
	if pr != "" {
		links = []string{pr}
	}
	switch {
	case run.Writes && pr != "" && !prExisted:
		return resolved(harness.OutcomeReport{Outcome: work.OutcomePROpened, Summary: "Opened a pull request for " + run.Title,
			Links: links, Checkpoint: &work.Checkpoint{Phase: "pr_opened", Branch: run.Branch, PRURL: pr}})
	case !claudeenv.Finished(state):
		return resolved(harness.OutcomeReport{Outcome: work.OutcomeFailed, Links: links, FailureReason: string(work.FailureAgentError),
			Summary: fmt.Sprintf("%s run failed: the session ended %s without a final message", claudeenv.Name, state.ExitReason)})
	case box.Outcome.Valid():
		box.Links = links
		if box.Outcome == work.OutcomeStuck && box.StuckReason == "" {
			box.StuckReason = "the session reported stuck without a reason"
		}
		return box
	case !run.Writes && pr != "":
		return resolved(harness.OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Summary: "Read the change for " + run.Title,
			Links: links, Checkpoint: &work.Checkpoint{Phase: "reviewed", Branch: run.Branch, PRURL: pr}})
	case pr != "":
		return resolved(harness.OutcomeReport{Outcome: work.OutcomePRUpdated, Summary: "Updated the pull request for " + run.Title,
			Links: links, Checkpoint: &work.Checkpoint{Phase: "pr_updated", Branch: run.Branch, PRURL: pr}})
	default:
		return resolved(harness.OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Summary: "Finished without opening a pull request"})
	}
}
