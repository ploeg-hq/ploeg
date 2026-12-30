package httpapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/taskprompt"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	// DefaultOwnComputerTimeout is how long a person keeps a Run they took to
	// their own computer before it waits to be taken again.
	DefaultOwnComputerTimeout = 7 * 24 * time.Hour
	// allTeams offers a person's own computer in every Team.
	allTeams = "*"
	// deliverBranchWait bounds the forge calls that open the pull request of a
	// Run a person hands in.
	deliverBranchWait = 45 * time.Second
	handInBodyLimit   = 2 * harness.MaxDropBoxBytes
)

// OwnComputer says in which Teams a person may do a writing Role's work on
// their own computer, and for how long they keep a Run they took (ADR-0230).
// The zero value offers it nowhere.
type OwnComputer struct {
	Teams   []string
	Timeout time.Duration
	// comparesModels are the Teams that every Team does not include, because
	// their plan demands a reviewer on another model.
	comparesModels []string
}

// ParseOwnComputer reads PLOEG_OWN_COMPUTER_TEAMS, a comma-separated list of
// Teams or "*" for all, and PLOEG_OWN_COMPUTER_TIMEOUT. A Team whose plan
// demands that its reviewer runs another model than its writer cannot be
// named: nothing tells Ploeg which model a person's own agent runs (ADR-0163).
func ParseOwnComputer(teams, timeout string, plans plan.Plans) (OwnComputer, error) {
	out := OwnComputer{Timeout: DefaultOwnComputerTimeout}
	for name, p := range plans {
		if p.IndependentReview != nil && p.IndependentReview.Model {
			out.comparesModels = append(out.comparesModels, name)
		}
	}
	for _, name := range strings.Split(teams, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if slices.Contains(out.comparesModels, name) {
			return OwnComputer{}, fmt.Errorf("PLOEG_OWN_COMPUTER_TEAMS names team %q, whose plan sets independentReview.model: nothing proves which model a person's own agent runs, so its reviewer may run the same one (ADR-0163, ADR-0230)", name)
		}
		out.Teams = append(out.Teams, name)
	}
	if timeout = strings.TrimSpace(timeout); timeout != "" {
		d, err := time.ParseDuration(timeout)
		if err != nil || d < time.Minute {
			return OwnComputer{}, errors.New("PLOEG_OWN_COMPUTER_TIMEOUT must be a duration of at least a minute, such as 168h")
		}
		out.Timeout = d
	}
	return out, nil
}

func (o OwnComputer) offeredIn(team string) bool {
	return slices.Contains(o.Teams, team) || (slices.Contains(o.Teams, allTeams) && !slices.Contains(o.comparesModels, team))
}

func (o OwnComputer) hold() time.Duration {
	return cmp.Or(o.Timeout, DefaultOwnComputerTimeout)
}

// Offered reports for each Role of a Team whether its person may do its work
// on their own computer: the Team offers it, and the Role writes in its plan.
// A reviewing Role stays with an agent, so that people do not judge their own
// work.
func (o OwnComputer) Offered(facts func(team string) []plan.RoleFacts) func(team, role string) bool {
	return func(team, role string) bool {
		return o.offeredIn(team) && slices.ContainsFunc(facts(team), func(f plan.RoleFacts) bool { return f.Name == role && f.Writes })
	}
}

func (s *Server) offersOwnComputer(team, role string) bool {
	engine, ok := s.Engine.(PlanFacts)
	return ok && s.OperatorConfig.OwnComputer.Offered(engine.PlanFacts)(team, role)
}

func ownComputerOffer() store.OperatorAllowedHarness {
	qualified := "qualified"
	return store.OperatorAllowedHarness{Key: store.HarnessOwnComputer, Name: store.HarnessOwnComputer, Qualification: &qualified}
}

// describeRuntimeOwnComputer adds the choice for a person's own computer to the
// Roles of a runtime Team, whose view otherwise names one Harness per Role.
func (s *Server) describeRuntimeOwnComputer(t store.RuntimeTeam, view map[string]any) {
	roles := runtimeRoles(t.Manifest)
	for i, r := range t.Manifest.Roles() {
		if s.offersOwnComputer(t.Key, r.Name) {
			own := ownComputerOffer()
			name, profile, _ := strings.Cut(r.Harness, "/")
			roles[i]["harnesses"] = []store.OperatorAllowedHarness{
				{Key: r.Harness, Name: name, Profile: optionalString(profile), Qualification: own.Qualification, Default: true}, own}
		}
	}
	view["roles"] = roles
}

func (s *Server) admitsOwnComputer(w http.ResponseWriter, team string, roles []string) bool {
	if slices.ContainsFunc(roles, func(role string) bool { return s.offersOwnComputer(team, role) }) {
		return true
	}
	why := "this installation does not offer it to the Team (PLOEG_OWN_COMPUTER_TEAMS)"
	if s.OperatorConfig.OwnComputer.offeredIn(team) {
		why = "a person does only the work of a Role that writes there"
	}
	operatorError(w, 422, "harness_not_allowed", "Harness "+store.HarnessOwnComputer+" is not allowed for "+rolesLabel(roles)+" of team "+team+": "+why+".")
	return false
}

func rolesLabel(roles []string) string {
	labels := make([]string, 0, len(roles))
	for _, role := range roles {
		labels = append(labels, roleLabel(role))
	}
	return strings.Join(labels, ", ")
}

func (s *Server) registerOwnComputer(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/operator/work-items/{id}/take", s.handleTake)
	mux.HandleFunc("POST /api/v1/operator/work-items/{id}/hand-in", s.handleHandIn)
	mux.HandleFunc("POST /api/v1/operator/work-items/{id}/hand-back", s.handleHandBack)
}

// takeResponse is what a person needs to do a Run on their own computer: the
// Run, where its work goes and what to tell their agent. It holds no
// credential, because the person uses their own.
type takeResponse struct {
	SchemaVersion string         `json:"schemaVersion"`
	Run           clientClaimRun `json:"run"`
	AlreadyTaken  bool           `json:"alreadyTaken"`
	Work          takenWork      `json:"work"`
}

type takenWork struct {
	Repository clientClaimRepository `json:"repository"`
	// Ref is the branch the work starts from: Branch when BranchExists, else
	// BaseBranch.
	Ref          string    `json:"ref"`
	Branch       string    `json:"branch"`
	BaseBranch   string    `json:"baseBranch"`
	BranchExists bool      `json:"branchExists"`
	Title        string    `json:"title"`
	Reference    string    `json:"reference"`
	Prompt       string    `json:"prompt"`
	HeldUntil    time.Time `json:"heldUntil"`
}

type ownComputerCall struct {
	consumer OperatorPrincipal
	// person is who the Run must act for and auditActor who the audit log
	// names.
	person, auditActor string
	item               work.WorkItem
	itemID             int64
}

func (s *Server) ownComputerCall(w http.ResponseWriter, r *http.Request) (ownComputerCall, bool) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return ownComputerCall{}, false
	}
	id, ok := operatorID(w, r)
	if !ok {
		return ownComputerCall{}, false
	}
	item, err := s.Store.WorkItem(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrWorkItemNotFound) || (err == nil && !p.AllowsTeam(item.Team)):
		operatorError(w, 404, "not_found", "The resource was not found in the consumer's scope.")
		return ownComputerCall{}, false
	case err != nil:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not read the Work Item.", err)
		return ownComputerCall{}, false
	}
	return ownComputerCall{consumer: p, person: store.ActingPerson(r.Context(), actor), auditActor: operatorAuditActor(r, p, actor), item: item, itemID: id}, true
}

// handleTake starts a Work Item's Run for the person it acts for, on their own
// computer. Taking it again answers the same Run, for a person who lost the
// answer or moved to another computer.
func (s *Server) handleTake(w http.ResponseWriter, r *http.Request) {
	call, ok := s.ownComputerCall(w, r)
	if !ok {
		return
	}
	if s.TransactionTokens != nil && s.teamSponsor(call.item.Team) == "" {
		operatorError(w, 409, "team_without_sponsor", unsponsoredTeam(call.item.Team))
		return
	}
	if call.item.PreparesRepository() {
		refusePrepareUnsupported(w, call.item.Team, "a person's own computer pushes without the worker's forge proxy, where a prepare Run's one deliverable is enforced")
		return
	}
	if call.item.Target == nil || !call.item.Target.Resolved() {
		operatorError(w, 409, "no_target", "The Work Item has no resolved repository, so nobody can work on it.")
		return
	}
	run, err := s.Store.TakeOwnComputerRun(r.Context(), call.itemID, call.person, call.auditActor, s.OperatorConfig.OwnComputer.hold())
	if err != nil {
		s.refuseOwnComputer(w, call, err)
		return
	}
	if !run.AlreadyTaken {
		s.recordRunConfig(r.Context(), run.RunToken, run.Team, run.Role, true, runHarness{Name: store.HarnessOwnComputer})
		s.Log.Info("run taken to a person's own computer", "team", run.Team, "role", run.Role, "work_item", call.item.ID,
			"shift", run.ShiftID, "round", run.Round, "consumer", call.consumer.Name)
	}
	w.Header().Set("Cache-Control", "no-store")
	operatorJSON(w, http.StatusOK, s.takenBody(r.Context(), run))
}

func (s *Server) takenBody(ctx context.Context, run store.OwnComputerRun) takeResponse {
	task := s.carriedTask(ctx, run.ClientClaim)
	if s.WorkItemLink != nil {
		task.spec.WorkItemURL = s.WorkItemLink(ctx, run.Item)
	}
	target := *run.Item.Target
	return takeResponse{
		SchemaVersion: "1.0",
		Run: clientClaimRun{ID: strconv.FormatInt(run.RunID, 10), WorkItemID: run.Item.ID, ShiftID: strconv.FormatInt(run.ShiftID, 10),
			Team: run.Team, Role: run.Role, Round: run.Round, Writes: run.Writes, ActsFor: run.ActsFor},
		AlreadyTaken: run.AlreadyTaken,
		Work: takenWork{
			Repository: clientClaimRepository{Forge: target.Forge, Owner: target.Owner, Repo: target.Repo},
			Ref:        task.ref, Branch: run.Branch, BaseBranch: task.base, BranchExists: task.branchExists,
			Title: run.Item.Title, Reference: work.Reference(run.Item), HeldUntil: run.Deadline,
			Prompt: taskprompt.ForRun(task.spec, false, run.Writes, "", task.branchExists) +
				taskprompt.OwnComputerContract(task.spec, task.base, task.branchExists),
		},
	}
}

// BranchDeliverer is implemented by pkg/shiftengine. Without it, or without an
// account at the repository's forge, nobody can hand a Run in.
type BranchDeliverer interface {
	DeliverBranch(ctx context.Context, item work.WorkItem, pr provider.NewPullRequest) (harness.Delivery, error)
}

type handInRequest struct {
	RunID string `json:"runId"`
	// Report is the report the person's agent wrote: the JSON object, or a
	// string with the text of its file, which may be damaged. Absent when a
	// person did the work without one.
	Report json.RawMessage `json:"report"`
}

// handleHandIn ends a Run its person did on their own computer. What the
// forge shows on the Run's branch decides whether it delivered, never the
// report (ADR-0059): Ploeg opens the pull request when there is none yet.
func (s *Server) handleHandIn(w http.ResponseWriter, r *http.Request) {
	call, ok := s.ownComputerCall(w, r)
	if !ok {
		return
	}
	var in handInRequest
	if !decodeCommand(w, r, handInBodyLimit, &in) {
		return
	}
	raw, ok := reportText(in.Report)
	runID, valid := optionalRunID(in.RunID)
	if !ok || !valid {
		operatorError(w, 400, "invalid_command", "Send runId, the id of the Run, and optionally report: the JSON object the agent wrote, or the text of its file.")
		return
	}
	var box harness.OutcomeReport
	if len(raw) > 0 {
		var err error
		if box, err = harness.ReadReport(raw); err != nil {
			operatorError(w, 400, "invalid_report", "The report is not a JSON object: "+err.Error()+".")
			return
		}
	}
	run, err := s.Store.OwnComputerRunTakenBy(r.Context(), call.itemID, runID, call.person)
	if err != nil {
		s.refuseOwnComputer(w, call, err)
		return
	}
	report, ok := s.ownComputerReport(w, r, call.item, run, box, raw)
	if !ok {
		return
	}
	if err := validateOutcomeReport(report); err != nil {
		operatorError(w, 400, "invalid_report", "Ploeg cannot take the report: "+err.Error()+".")
		return
	}
	if err := s.applyOutcome(r.Context(), run.RunToken, report); err != nil {
		if errors.Is(err, store.ErrUnknownRun) {
			err = store.ErrRunNotTaken
		}
		s.refuseOwnComputer(w, call, err)
		return
	}
	link := ""
	if report.Delivery != nil {
		link = report.Delivery.URL
	}
	if err := s.Store.RecordHandIn(r.Context(), call.itemID, run.RunID, call.auditActor, report.Outcome, link); err != nil {
		s.Log.Warn("a hand-in is not in the audit log; the run ended", "work_item", call.item.ID, "run", run.RunID, "err", err)
	}
	s.Log.Info("run handed in from a person's own computer", "team", run.Team, "role", run.Role, "work_item", call.item.ID,
		"outcome", report.Outcome, "consumer", call.consumer.Name)
	operatorJSON(w, http.StatusOK, map[string]any{"schemaVersion": "1.0", "runId": strconv.FormatInt(run.RunID, 10), "outcome": report.Outcome,
		"summary": optionalString(report.Summary), "stuckReason": optionalString(report.StuckReason), "pullRequest": optionalString(link)})
}

// ownComputerReport is what a person hands in, resolved as the worker resolves
// a drop box: the forge decides delivery and the report carries the words. It
// answers the request itself when there is nothing to settle the Run with,
// which leaves the Run with its person.
func (s *Server) ownComputerReport(w http.ResponseWriter, r *http.Request, item work.WorkItem, run store.OwnComputerTaken, box harness.OutcomeReport, raw []byte) (harness.OutcomeReport, bool) {
	box.Usage = nil
	if box.Outcome == work.OutcomeStuck && strings.TrimSpace(box.StuckReason) != "" {
		return harness.MergeDropBox(harness.OutcomeReport{}, box), true
	}
	engine, can := s.Engine.(BranchDeliverer)
	if !can {
		operatorError(w, 503, "forge_unavailable", "This installation cannot open pull requests, so nobody can hand a Run in.")
		return harness.OutcomeReport{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), deliverBranchWait)
	defer cancel()
	delivery, err := engine.DeliverBranch(ctx, item, newPullRequest(item, run.Branch, box, raw))
	nothing := errors.Is(err, provider.ErrNothingPushed)
	if err != nil && !nothing {
		s.Log.Error("a hand-in could not open its pull request; the run stays with its person", "work_item", item.ID, "run", run.RunID, "err", err)
		operatorError(w, 503, "forge_unavailable", "Ploeg could not find or open the pull request of branch "+run.Branch+" on the forge. The Run stays yours; hand it in again.")
		return harness.OutcomeReport{}, false
	}
	if nothing {
		delivery = harness.Delivery{Forge: item.Target.Forge, Repository: item.Target.Owner + "/" + item.Target.Repo, Branch: run.Branch, Observed: harness.DeliveryNone}
	}
	report := harness.OutcomeReport{Delivery: &delivery}
	known := slices.Contains(run.PriorLinks, delivery.URL)
	switch {
	case nothing, delivery.Head == run.Delivered:
		delivery.Observed, delivery.HeadBefore = harness.DeliveryNone, run.Delivered
		if !explainsNoChange(box) {
			operatorError(w, 409, "nothing_pushed", "Branch "+run.Branch+" holds no new commit on the forge, and the report does not say why nothing had to change. Commit and push the work, then hand it in again.")
			return harness.OutcomeReport{}, false
		}
		report.Outcome, report.Summary = work.OutcomeNoChangeNeeded, "Finished without changing the code"
	case known && run.Delivered != "":
		delivery.Observed, delivery.HeadBefore = harness.DeliveryUpdated, run.Delivered
		report.Outcome, report.Summary = work.OutcomePRUpdated, "Updated the pull request for "+run.Title
	default:
		delivery.Observed = harness.DeliveryOpened
		report.Outcome, report.Summary = work.OutcomePROpened, "Opened a pull request for "+run.Title
	}
	if delivery.URL != "" {
		report.Links = []string{delivery.URL}
	}
	if report.Outcome.AssertsDelivery() {
		report.Checkpoint = &work.Checkpoint{Phase: string(report.Outcome), Branch: run.Branch, PRURL: delivery.URL}
	}
	return harness.MergeDropBox(report, box), true
}

func explainsNoChange(box harness.OutcomeReport) bool {
	return box.Outcome == work.OutcomeNoChangeNeeded || strings.TrimSpace(box.Solution) != "" ||
		len(box.Questions)+len(box.FindingAnswers)+len(box.QuestionAnswers)+len(box.CommentAnswers) > 0
}

// newPullRequest is the pull request Ploeg opens for a person's branch, with
// the title and description their agent wrote for it. Its description always
// names the Work Item.
func newPullRequest(item work.WorkItem, branch string, box harness.OutcomeReport, raw []byte) provider.NewPullRequest {
	title, description := harness.PullRequestText(raw)
	if description == "" {
		description = problemAndSolution(box)
	}
	if ref := work.Reference(item); !strings.Contains(description, ref) {
		description = strings.TrimSpace(description + "\n\n" + ref)
	}
	return provider.NewPullRequest{Branch: branch, Base: cmp.Or(item.Target.BaseBranch, "main"), Title: cmp.Or(title, item.Title), Body: description}
}

func problemAndSolution(box harness.OutcomeReport) string {
	var parts []string
	for _, part := range []struct{ heading, text string }{{"## Problem", box.Problem}, {"## Solution", box.Solution}} {
		if text := strings.TrimSpace(part.text); text != "" {
			parts = append(parts, part.heading+"\n\n"+text)
		}
	}
	return strings.Join(parts, "\n\n")
}

type handBackRequest struct {
	RunID string `json:"runId"`
	// ToAgent gives the work to the agent the Role normally has, instead of
	// leaving it for the person to take again.
	ToAgent bool `json:"toAgent"`
}

func (s *Server) handleHandBack(w http.ResponseWriter, r *http.Request) {
	call, ok := s.ownComputerCall(w, r)
	if !ok {
		return
	}
	var in handBackRequest
	if !decodeExecution(w, r, &in) {
		return
	}
	runID, valid := optionalRunID(in.RunID)
	if !valid {
		operatorError(w, 400, "invalid_command", "runId is the id of the Run.")
		return
	}
	run, err := s.Store.HandBackOwnComputerRun(r.Context(), store.OwnComputerHandBack{WorkItemID: call.itemID, RunID: runID,
		Person: call.person, Actor: call.auditActor, ToAgent: in.ToAgent, Selection: s.selections().RoleSelection})
	if err != nil {
		s.refuseOwnComputer(w, call, err)
		return
	}
	s.Log.Info("run handed back from a person's own computer", "work_item", call.item.ID, "run", run, "to_agent", in.ToAgent, "consumer", call.consumer.Name)
	operatorJSON(w, http.StatusOK, map[string]any{"schemaVersion": "1.0", "runId": strconv.FormatInt(run, 10), "toAgent": in.ToAgent})
}

func (s *Server) refuseOwnComputer(w http.ResponseWriter, call ownComputerCall, err error) {
	switch {
	case errors.Is(err, store.ErrNoOwnComputerRun):
		operatorError(w, 409, "no_own_computer_run", "No Run of this Work Item is for a person's own computer.")
	case errors.Is(err, store.ErrRunNotTaken):
		operatorError(w, 409, "not_taken", "Nobody works on this Run on their own computer: it was never taken, its time ran out or the work was stopped. When it waits again, take it again; the branch keeps what was pushed.")
	case errors.Is(err, store.ErrRunHandedIn):
		operatorError(w, 409, "already_handed_in", "This Run was handed in already.")
	case errors.Is(err, store.ErrRunPersonUnknown):
		operatorError(w, 409, "person_unknown", "Ploeg does not know which person this Run acts for, so nobody can take it. Give it to the agent instead.")
	case errors.Is(err, store.ErrNotRunPerson):
		operatorError(w, 403, "not_your_run", "Only the person this Run acts for can take it, hand it in or hand it back.")
	case errors.Is(err, store.ErrBranchHeld):
		operatorError(w, 409, "branch_held", "Another Run is writing the pull request's branch. Take this Run when that one has finished.")
	default:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not change the Run of Work Item "+call.item.ID+".", err)
	}
}

func reportText(raw json.RawMessage) ([]byte, bool) {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0, bytes.Equal(raw, []byte("null")):
		return nil, true
	case raw[0] == '{':
		return raw, true
	case raw[0] == '"':
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return nil, false
		}
		return bytes.TrimSpace([]byte(text)), true
	default:
		return nil, false
	}
}

func optionalRunID(raw string) (int64, bool) {
	if raw == "" {
		return 0, true
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}
