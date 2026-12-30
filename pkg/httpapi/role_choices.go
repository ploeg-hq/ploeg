package httpapi

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/toolregistry"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// Bounds of what one request may choose for one Role; no plan has more than
// maxRoleChoices Roles.
const (
	maxRoleChoices        = 16
	maxChoiceAgentRef     = 128
	maxChoiceAgentName    = 80
	maxChoiceInstructions = 4000
	maxChoiceOffers       = 50
	minChoiceBudgetUSD    = 0.1
	minChoiceMinutes      = 5
	maxChoiceMinutes      = 1440
	maxTrialTasks         = 100
)

var trialRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

const roleChoiceRule = "names each Role once and chooses at least one of: a harness key or a model alias from the Teams read; an agent with a name of at most 80 or a ref of at most 128 characters; instructions of at most 4000 characters; skills and tools, each a list of ids the Teams read gives for the Role; maxBudgetUsd from 0.1; maxMinutes from 5 to 1440; whenStuck, a choice of the same parts without a role, a whenStuck and a trial; trial, such a choice with a ref of at most 64 letters, digits, dots, dashes and underscores and with tasks from 1 to 100; and runsOn, which is own-computer or absent, and which whenStuck and trial do not have."

func validRoleChoices(choices work.RoleChoices) bool {
	seen := map[string]bool{}
	for _, c := range choices {
		if seen[c.Role] || !operatorName.MatchString(c.Role) || !validRoleChoice(c) {
			return false
		}
		seen[c.Role] = true
	}
	return len(choices) <= maxRoleChoices
}

func validRoleChoice(c work.RoleChoice) bool {
	switch {
	case c.Empty(),
		c.Harness != "" && !admissionHarness.MatchString(c.Harness),
		c.Model != "" && !admissionModel.MatchString(c.Model),
		!plainLine(c.Agent.Ref, maxChoiceAgentRef), !plainLine(c.Agent.Name, maxChoiceAgentName),
		!plainText(c.Instructions, maxChoiceInstructions), c.Instructions != "" && strings.TrimSpace(c.Instructions) == "",
		!validOffers(c.Skills), !validOffers(c.Tools),
		c.MaxBudgetUSD != 0 && !(c.MaxBudgetUSD >= minChoiceBudgetUSD && !math.IsInf(c.MaxBudgetUSD, 1)),
		c.MaxMinutes != 0 && (c.MaxMinutes < minChoiceMinutes || c.MaxMinutes > maxChoiceMinutes),
		c.RunsOn != "" && c.RunsOn != work.RunsOnOwnComputer,
		c.WhenStuck != nil && !validNestedChoice(*c.WhenStuck),
		c.Trial != nil && (!trialRef.MatchString(c.Trial.Ref) || c.Trial.Tasks < 1 || c.Trial.Tasks > maxTrialTasks || !validNestedChoice(c.Trial.RoleChoice)):
		return false
	}
	return true
}

func validNestedChoice(c work.RoleChoice) bool {
	return c.Role == "" && c.WhenStuck == nil && c.Trial == nil && c.RunsOn == "" && validRoleChoice(c)
}

func plainLine(text string, limit int) bool {
	return text == strings.TrimSpace(text) && plainText(text, limit) && !strings.ContainsAny(text, "\n\t")
}

func plainText(text string, limit int) bool {
	return utf8.ValidString(text) && utf8.RuneCountInString(text) <= limit &&
		!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' })
}

func validOffers(refs []string) bool {
	return len(refs) <= maxChoiceOffers && !slices.ContainsFunc(refs, func(ref string) bool {
		return !operatorName.MatchString(ref)
	})
}

func normalRoleChoices(choices work.RoleChoices) work.RoleChoices {
	out := choices.Sorted()
	for i := range out {
		out[i] = normalRoleChoice(out[i])
	}
	return out
}

func normalRoleChoice(c work.RoleChoice) work.RoleChoice {
	c.Harness = normalHarnessKey(c.Harness)
	c.Skills = normalOffers(c.Skills)
	c.Tools = normalOffers(c.Tools)
	if c.WhenStuck != nil {
		next := normalRoleChoice(*c.WhenStuck)
		next.Role = c.Role
		c.WhenStuck = &next
	}
	if c.Trial != nil {
		trial := work.RoleTrial{Ref: c.Trial.Ref, Tasks: c.Trial.Tasks, RoleChoice: normalRoleChoice(c.Trial.RoleChoice)}
		trial.Role = c.Role
		c.Trial = &trial
	}
	return c
}

func normalOffers(refs []string) []string {
	if refs == nil {
		return nil
	}
	out := slices.Compact(slices.Sorted(slices.Values(refs)))
	if out == nil {
		return []string{}
	}
	return out
}

// admitsRoleChoices reports whether every named Role is in the Team's plan
// and itself admits what was chosen for it (ADR-0216, ADR-0218), and answers
// the refusal itself. Unlike a choice for the whole Work Item, one a Role
// does not admit is refused and never falls back to its default.
func (s *Server) admitsRoleChoices(ctx context.Context, w http.ResponseWriter, team string, planned []string, itemHarness string, choices work.RoleChoices) bool {
	for _, c := range choices {
		if !slices.Contains(planned, c.Role) {
			operatorError(w, 422, "role_not_in_plan", "Role "+c.Role+" is not in the plan of team "+team+". Its Roles: "+strings.Join(planned, ", ")+".")
			return false
		}
		if !s.admitsRoleChoice(ctx, w, team, c) || !s.admitsRunsOn(w, team, itemHarness, c) || (c.WhenStuck != nil && !s.admitsRoleChoice(ctx, w, team, *c.WhenStuck)) ||
			(c.Trial != nil && !s.admitsTrial(ctx, w, team, c.Trial.RoleChoice)) {
			return false
		}
	}
	return true
}

// admitsTrial is admitsRoleChoice for a choice that is tried next to the one
// that stands on the Role (ADR-0224). Ploeg starts such a Run by itself, and
// beside a reading Run only when both have a cap, because a Run without one
// reserves the whole budget of its Shift.
func (s *Server) admitsTrial(ctx context.Context, w http.ResponseWriter, team string, c work.RoleChoice) bool {
	if !s.admitsRoleChoice(ctx, w, team, c) {
		return false
	}
	if s.selections().RoleSelection(team, c.Role).Carried(c.Harness) {
		operatorError(w, 422, "trial_needs_a_worker", "Harness "+c.Harness+" runs in a person's own client, so Ploeg cannot try it by itself on Role "+c.Role+" of team "+team+".")
		return false
	}
	if s.roleCap(team, c.Role) == 0 && !s.roleWrites(team, c.Role) {
		operatorError(w, 422, "trial_needs_a_cap", "Role "+c.Role+" of team "+team+" has no cap, so nothing can run beside it. Give the Role a cap in the Team's plan to try another agent on it.")
		return false
	}
	return true
}

func (s *Server) roleWrites(team, role string) bool {
	engine, ok := s.Engine.(PlanFacts)
	return ok && slices.ContainsFunc(engine.PlanFacts(team), func(f plan.RoleFacts) bool { return f.Name == role && f.Writes })
}

func (s *Server) admitsRoleChoice(ctx context.Context, w http.ResponseWriter, team string, c work.RoleChoice) bool {
	role := []string{c.Role}
	if c.Harness != "" && !s.admitsTeamHarness(w, team, role, c.Harness) {
		return false
	}
	if c.Model != "" && !s.admitsModel(w, team, role, c.Model) {
		return false
	}
	if roleCap := s.roleCap(team, c.Role); roleCap > 0 && c.MaxBudgetUSD > roleCap {
		operatorError(w, 422, "role_budget_above_cap", fmt.Sprintf("One Run of Role %s of team %s may spend at most US$ %.2f, and maxBudgetUsd can only lower that.", c.Role, team, roleCap))
		return false
	}
	return s.admitsRoleOffers(ctx, w, team, c)
}

func (s *Server) admitsRoleOffers(ctx context.Context, w http.ResponseWriter, team string, c work.RoleChoice) bool {
	if len(c.Skills) == 0 && len(c.Tools) == 0 {
		return true
	}
	grant, e := s.roleGrant(ctx, team, c.Role)
	if e != nil {
		toolError(w, e)
		return false
	}
	skills, tools := roleOffers(grant)
	if id, ok := notOffered(skills, c.Skills); ok {
		operatorError(w, 422, "skill_not_offered", "Skill source "+id+" is not given to Role "+c.Role+" of team "+team+". Given: "+offerIDs(skills)+".")
		return false
	}
	if id, ok := notOffered(tools, c.Tools); ok {
		operatorError(w, 422, "tool_not_offered", "MCP server "+id+" is not given to Role "+c.Role+" of team "+team+". Given: "+offerIDs(tools)+".")
		return false
	}
	return true
}

func notOffered(offers []store.OperatorRoleOffer, ids []string) (string, bool) {
	for _, id := range ids {
		if !slices.ContainsFunc(offers, func(o store.OperatorRoleOffer) bool { return o.ID == id }) {
			return id, true
		}
	}
	return "", false
}

func offerIDs(offers []store.OperatorRoleOffer) string {
	if len(offers) == 0 {
		return "none"
	}
	ids := make([]string, 0, len(offers))
	for _, o := range offers {
		ids = append(ids, o.ID)
	}
	return strings.Join(ids, ", ")
}

func (s *Server) roleGrant(ctx context.Context, team, role string) (toolregistry.Grant, *toolregistry.Error) {
	svc := s.toolService()
	if svc == nil {
		return toolregistry.Grant{}, nil
	}
	view, e := svc.TeamTools(ctx, team)
	if e != nil && e.Code == "unknown_team" {
		return toolregistry.Grant{}, nil
	}
	return view.Grants[role], e
}

func roleOffers(g toolregistry.Grant) (skills, tools []store.OperatorRoleOffer) {
	skills, tools = []store.OperatorRoleOffer{}, []store.OperatorRoleOffer{}
	for _, sk := range g.Skills {
		skills = append(skills, store.OperatorRoleOffer{ID: sk.ID, Key: sk.Key, Name: sk.Name, Contents: append([]string{}, sk.Skills...)})
	}
	for _, srv := range g.Servers {
		names := make([]string, 0, len(srv.Tools))
		for name := range srv.Tools {
			names = append(names, name)
		}
		slices.Sort(names)
		tools = append(tools, store.OperatorRoleOffer{ID: srv.ID, Key: srv.Key, Name: srv.Name, Contents: names})
	}
	return skills, tools
}

// PlanFacts is implemented by pkg/shiftengine. A ShiftEngine that also
// implements it tells people in which Round a Role works, whether it writes
// and what one Run may spend.
type PlanFacts interface {
	PlanFacts(team string) []plan.RoleFacts
}

// describePlanRoles adds what a person needs to choose for each Role: its
// place in the plan, its cap, and the skills and tools it was given. A
// registry that cannot be read leaves those two out.
func (s *Server) describePlanRoles(ctx context.Context, team *store.OperatorTeam) {
	var facts []plan.RoleFacts
	if engine, ok := s.Engine.(PlanFacts); ok {
		facts = engine.PlanFacts(team.ID)
	}
	var grants map[string]toolregistry.Grant
	if svc := s.toolService(); svc != nil {
		if view, e := svc.TeamTools(ctx, team.ID); e == nil {
			grants = view.Grants
		} else {
			s.Log.Warn("the Teams read leaves out the skills and tools of a Team", "team", team.ID, "err", e.Message)
		}
	}
	for i := range team.Roles {
		role := &team.Roles[i]
		if at := slices.IndexFunc(facts, func(f plan.RoleFacts) bool { return f.Name == role.ID }); at >= 0 {
			fact := facts[at]
			role.Round, role.Writes = &fact.Round, &fact.Writes
			if fact.CapUSD > 0 {
				role.MaxBudgetUSD = &fact.CapUSD
			}
		}
		if grants != nil {
			role.Skills, role.Tools = roleOffers(grants[role.ID])
		}
	}
}

func chosenGrant(g toolregistry.Grant, c work.RoleChoice) toolregistry.Grant {
	g.Servers = slices.DeleteFunc(slices.Clone(g.Servers), func(srv toolregistry.ServerGrant) bool { return !work.Keeps(c.Tools, srv.ID) })
	g.Skills = slices.DeleteFunc(slices.Clone(g.Skills), func(sk toolregistry.SkillGrant) bool { return !work.Keeps(c.Skills, sk.ID) })
	return g
}

func roleChoiceJSON(c work.RoleChoice) map[string]any {
	out := chosenJSON(c)
	out["role"], out["whenStuck"], out["trial"], out["runsOn"] = c.Role, nil, nil, nullString(c.RunsOn)
	if c.WhenStuck != nil {
		out["whenStuck"] = chosenJSON(*c.WhenStuck)
	}
	if c.Trial != nil {
		trial := chosenJSON(c.Trial.RoleChoice)
		trial["ref"], trial["tasks"] = c.Trial.Ref, c.Trial.Tasks
		out["trial"] = trial
	}
	return out
}

func chosenJSON(c work.RoleChoice) map[string]any {
	out := map[string]any{"harness": nullString(c.Harness), "model": nullString(c.Model), "agent": nil,
		"instructions": nullString(c.Instructions), "skills": c.Skills, "tools": c.Tools, "maxBudgetUsd": nil, "maxMinutes": nil}
	if c.Agent != (work.ChosenAgent{}) {
		out["agent"] = map[string]any{"ref": nullString(c.Agent.Ref), "name": nullString(c.Agent.Name)}
	}
	if c.MaxBudgetUSD > 0 {
		out["maxBudgetUsd"] = c.MaxBudgetUSD
	}
	if c.MaxMinutes > 0 {
		out["maxMinutes"] = c.MaxMinutes
	}
	return out
}
