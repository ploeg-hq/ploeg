package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// computerClaimWithin is how long a person's computer has to fetch the images
// of a Run pod and claim the Run with it.
const computerClaimWithin = time.Hour

// ComputerPod is the Run pod of one Harness of a Role, as the chart renders it
// for the cluster behind a credential gateway: it names no secret.
type ComputerPod struct {
	Team    string          `json:"team"`
	Role    string          `json:"role"`
	Harness string          `json:"harness"`
	Pod     json.RawMessage `json:"pod"`
}

// ComputerPods are the Run pods a person may run on their own computer
// (ADR-0232). None offers it nowhere.
type ComputerPods []ComputerPod

// ReadComputerPods reads the file PLOEG_OWN_COMPUTER_PODS_FILE names, a JSON
// list of ComputerPod; no file is none. Every Team in it must run behind a
// credential gateway, which gates reports: without one a Run pod holds Ploeg's
// own credentials.
func ReadComputerPods(file string, gates func(team string) bool) (ComputerPods, error) {
	if file == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("PLOEG_OWN_COMPUTER_PODS_FILE: %w", err)
	}
	var pods ComputerPods
	if err := json.Unmarshal(raw, &pods); err != nil {
		return nil, fmt.Errorf("PLOEG_OWN_COMPUTER_PODS_FILE: %w", err)
	}
	for i, p := range pods {
		switch {
		case p.Team == "" || p.Harness == "" || !strings.HasPrefix(string(p.Pod), "{"):
			return nil, errors.New("PLOEG_OWN_COMPUTER_PODS_FILE: every entry names a team, a harness and a pod")
		case !gates(p.Team):
			return nil, fmt.Errorf("PLOEG_OWN_COMPUTER_PODS_FILE: team %s runs behind no credential gateway, so its Run pod holds Ploeg's own credentials and cannot leave the cluster (ADR-0232)", p.Team)
		case slices.ContainsFunc(pods[:i], func(o ComputerPod) bool { return o.Team == p.Team && o.Role == p.Role && o.Harness == p.Harness }):
			return nil, fmt.Errorf("PLOEG_OWN_COMPUTER_PODS_FILE: team %s Role %q names Harness %s twice", p.Team, p.Role, p.Harness)
		}
	}
	return pods, nil
}

func (p ComputerPods) pod(team, role, harness string) (json.RawMessage, bool) {
	at := slices.IndexFunc(p, func(o ComputerPod) bool { return o.Team == team && o.Role == role && o.Harness == harness })
	if at < 0 {
		return nil, false
	}
	return p[at].Pod, true
}

// Harnesses returns for each Role of a Team the Harness keys its person may
// run on their own computer. A Role that only reads has none: who owns the
// computer can change what its agent says, and nobody judges their own work.
func (p ComputerPods) Harnesses(facts func(team string) []plan.RoleFacts) func(team, role string) []string {
	return func(team, role string) []string {
		var keys []string
		for _, o := range p {
			if o.Team == team && o.Role == role {
				keys = append(keys, o.Harness)
			}
		}
		if len(keys) == 0 || !slices.ContainsFunc(facts(team), func(f plan.RoleFacts) bool { return f.Name == role && f.Writes }) {
			return nil
		}
		return keys
	}
}

func (s *Server) computerHarnesses(team, role string) []string {
	engine, ok := s.Engine.(PlanFacts)
	if !ok {
		return nil
	}
	return s.OperatorConfig.ComputerPods.Harnesses(engine.PlanFacts)(team, role)
}

func (s *Server) admitsRunsOn(w http.ResponseWriter, team, itemHarness string, c work.RoleChoice) bool {
	if c.RunsOn != work.RunsOnOwnComputer {
		return true
	}
	offered := s.computerHarnesses(team, c.Role)
	if len(offered) == 0 {
		operatorError(w, 422, "own_computer_not_offered", "Role "+roleLabel(c.Role)+" of team "+team+" runs only on the cluster: this installation offers a person's own computer for none of its Harnesses.")
		return false
	}
	asked := c.Harness
	if asked == "" {
		asked = itemHarness
	}
	if harness, _ := s.selections().RoleSelection(team, c.Role).Resolve(asked, ""); !slices.Contains(offered, harness) {
		operatorError(w, 422, "own_computer_not_offered", "Harness "+harness+" of Role "+roleLabel(c.Role)+" of team "+team+" runs only on the cluster. On a person's own computer: "+strings.Join(offered, ", ")+".")
		return false
	}
	return true
}

func (s *Server) registerComputerRuns(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/operator/work-items/{id}/computer-run", s.handleComputerRun)
	mux.HandleFunc("POST /api/v1/operator/work-items/{id}/computer-run/to-cluster", s.handleComputerRunToCluster)
}

type computerRunResponse struct {
	SchemaVersion string             `json:"schemaVersion"`
	Run           clientClaimRun     `json:"run"`
	Harness       string             `json:"harness"`
	Model         *string            `json:"model"`
	Session       computerRunSession `json:"session"`
	// Pod is the pod template the cluster runs this Role's Harness with.
	Pod json.RawMessage `json:"pod"`
}

type computerRunSession struct {
	ID string `json:"id"`
	// Ticket opens the credential gateway for this one Run. It is given once
	// and belongs in the tunnel beside the Run pod, never in the pod.
	Ticket  string    `json:"ticket"`
	ClaimBy time.Time `json:"claimBy"`
}

type computerCall struct {
	consumer OperatorPrincipal
	// person is who the Run must act for and auditActor who the audit log
	// names.
	person, auditActor string
	item               work.WorkItem
	itemID             int64
}

func (s *Server) computerCall(w http.ResponseWriter, r *http.Request) (computerCall, bool) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return computerCall{}, false
	}
	id, ok := operatorID(w, r)
	if !ok {
		return computerCall{}, false
	}
	item, err := s.Store.WorkItem(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrWorkItemNotFound) || (err == nil && !p.AllowsTeam(item.Team)):
		operatorError(w, 404, "not_found", "The resource was not found in the consumer's scope.")
		return computerCall{}, false
	case err != nil:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not read the Work Item.", err)
		return computerCall{}, false
	}
	return computerCall{consumer: p, person: store.ActingPerson(r.Context(), actor), auditActor: operatorAuditActor(r, p, actor), item: item, itemID: id}, true
}

// handleComputerRun hands the person a Work Item's Run acts for the pod that
// does it and a ticket for the credential gateway. The Run starts when a
// worker in that pod claims it.
func (s *Server) handleComputerRun(w http.ResponseWriter, r *http.Request) {
	call, ok := s.computerCall(w, r)
	if !ok {
		return
	}
	if limit := s.maxRunning(call.item.Team); limit > 0 {
		running, err := s.Store.RunningRuns(r.Context(), call.item.Team)
		if err != nil {
			s.operatorUnavailable(w, "unavailable", "Ploeg could not count the Team's Runs.", err)
			return
		}
		if running >= limit {
			operatorError(w, 409, "team_full", fmt.Sprintf("Team %s already has %d Runs, the most it may have at once. Start this one when one of them has finished.", call.item.Team, running))
			return
		}
	}
	session, err := s.Store.StartComputerSession(r.Context(), call.itemID, call.person, call.auditActor, computerClaimWithin)
	if err != nil {
		s.refuseComputerRun(w, call, err)
		return
	}
	pod, ok := s.OperatorConfig.ComputerPods.pod(session.Team, session.Role, session.Harness)
	if !ok {
		operatorError(w, 409, "own_computer_not_offered", "This installation no longer offers Harness "+session.Harness+" on a person's own computer. Move the Run to the cluster.")
		return
	}
	s.Log.Info("run pod handed to a person's own computer", "team", session.Team, "role", session.Role, "work_item", call.item.ID,
		"run", session.RunID, "session", session.ID, "consumer", call.consumer.Name)
	w.Header().Set("Cache-Control", "no-store")
	operatorJSON(w, http.StatusOK, computerRunResponse{SchemaVersion: "1.0",
		Run: clientClaimRun{ID: strconv.FormatInt(session.RunID, 10), WorkItemID: call.item.ID, ShiftID: strconv.FormatInt(session.ShiftID, 10),
			Team: session.Team, Role: session.Role, Round: session.Round, Writes: session.Writes, ActsFor: session.Person},
		Harness: session.Harness, Model: optionalString(session.Model),
		Session: computerRunSession{ID: session.ID, Ticket: session.Ticket, ClaimBy: session.ClaimBy}, Pod: pod})
}

func (s *Server) handleComputerRunToCluster(w http.ResponseWriter, r *http.Request) {
	call, ok := s.computerCall(w, r)
	if !ok {
		return
	}
	run, err := s.Store.MoveComputerRunToCluster(r.Context(), store.MoveToCluster{WorkItemID: call.itemID, Person: call.person, Actor: call.auditActor,
		Selection: s.selections().RoleSelection})
	if err != nil {
		s.refuseComputerRun(w, call, err)
		return
	}
	s.Log.Info("run moved from a person's own computer to the cluster", "work_item", call.item.ID, "run", run, "consumer", call.consumer.Name)
	operatorJSON(w, http.StatusOK, map[string]any{"schemaVersion": "1.0", "runId": strconv.FormatInt(run, 10)})
}

func (s *Server) refuseComputerRun(w http.ResponseWriter, call computerCall, err error) {
	switch {
	case errors.Is(err, store.ErrNoComputerRun):
		operatorError(w, 409, "no_computer_run", "No Run of this Work Item waits for a person's own computer.")
	case errors.Is(err, store.ErrComputerRunStarted):
		operatorError(w, 409, "already_running", "This Run already runs on its person's computer. Stop it there first.")
	case errors.Is(err, store.ErrRunPersonUnknown):
		operatorError(w, 409, "person_unknown", "Ploeg does not know which person this Run acts for, so nobody can start it on their computer. Move it to the cluster instead.")
	case errors.Is(err, store.ErrNotRunPerson):
		operatorError(w, 403, "not_your_run", "Only the person this Run acts for can start it on their computer or move it to the cluster.")
	default:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not change the Run of Work Item "+call.item.ID+".", err)
	}
}

func (s *Server) handleGatewayComputer(w http.ResponseWriter, r *http.Request) {
	g := s.CredentialGateways
	if g == nil {
		http.Error(w, "credential gateways are not configured", http.StatusNotFound)
		return
	}
	binding, ok := g.authenticate(r)
	if !ok {
		http.Error(w, "credential gateway unauthenticated", http.StatusUnauthorized)
		return
	}
	var req gatewaycontract.ComputerRequest
	if err := decodeBounded(w, r, gatewayBodyLimit, &req); err != nil || req.Ticket == "" {
		http.Error(w, `body must be {"ticket": "..."}`, http.StatusBadRequest)
		return
	}
	session, err := s.Store.ComputerSessionOf(r.Context(), req.Ticket)
	if errors.Is(err, store.ErrNoComputerRun) || (err == nil && !slices.Contains(binding.Teams, session.Team)) {
		http.Error(w, "the ticket opens no Run", http.StatusForbidden)
		return
	}
	if err != nil {
		http.Error(w, "session state unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, gatewaycontract.Computer{SessionID: session.ID, Team: session.Team, Role: session.Role})
}

type computerSessionKey struct{}

// withComputerSession marks the claim of a pod on a person's own computer, so
// that it gets the one Run its session is for and never another.
func withComputerSession(ctx context.Context, pin gatewaycontract.Pin) context.Context {
	if !pin.OnOwnComputer() {
		return ctx
	}
	return context.WithValue(ctx, computerSessionKey{}, pin.PodUID)
}

func computerSessionFrom(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(computerSessionKey{}).(string)
	return id, ok
}

func (s *Server) claimRun(ctx context.Context, req claimRequest) (*store.ClaimedRun, error) {
	limit := s.roleCap(req.Team, req.Role)
	session, onComputer := computerSessionFrom(ctx)
	if !onComputer {
		return s.Store.ClaimRoleFor(ctx, req.Team, req.Role, req.harnessKey(), s.LeaseTTL, limit, s.maxRunning(req.Team))
	}
	run, err := s.Store.ClaimComputerRun(ctx, session, req.Team, req.Role, req.harnessKey(), s.LeaseTTL, limit, s.maxRunning(req.Team))
	if errors.Is(err, store.ErrBranchHeld) {
		return nil, store.ErrNoWork
	}
	return run, err
}
