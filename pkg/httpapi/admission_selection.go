package httpapi

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func normalHarnessKey(key string) string {
	if key == "acp" {
		return store.HarnessKey("acp", "")
	}
	return key
}

func (s *Server) selections() RunSelections {
	return RunSelections{Harnesses: s.OperatorConfig.TeamHarnesses, LLM: s.LLMControl, Runtime: s.runtimeHarness}
}

// runtimeHarness is the Harness a runtime Team's Role runs on.
func (s *Server) runtimeHarness(teamKey, role string) (string, bool) {
	rt, ok := s.runtimeTeam(teamKey)
	if !ok {
		return "", false
	}
	for _, r := range rt.Manifest.Roles() {
		if r.Name == role {
			return r.Harness, true
		}
	}
	return "", false
}

func (s *Server) admissionSelection(w http.ResponseWriter, in store.AdmitOperatorWorkItem) bool {
	roles, _ := s.Engine.PlanRoles(in.Team)
	if in.Harness != "" && !s.admitsTeamHarness(w, in.Team, roles, in.Harness) {
		return false
	}
	if in.Model != "" && !s.admitsModel(w, in.Team, roles, in.Model) {
		return false
	}
	return s.admitsRoleChoices(w, in.Team, roles, in.Roles)
}

// maxRoleChoices is how many Roles one request may choose for; no plan has
// more.
const maxRoleChoices = 16

func validRoleChoices(choices work.RoleChoices) bool {
	seen := map[string]bool{}
	for _, c := range choices {
		switch {
		case seen[c.Role] || !operatorName.MatchString(c.Role) || (c.Harness == "" && c.Model == ""):
			return false
		case c.Harness != "" && !admissionHarness.MatchString(c.Harness):
			return false
		case c.Model != "" && !admissionModel.MatchString(c.Model):
			return false
		}
		seen[c.Role] = true
	}
	return len(choices) <= maxRoleChoices
}

func normalRoleChoices(choices work.RoleChoices) work.RoleChoices {
	out := choices.Sorted()
	for i := range out {
		out[i].Harness = normalHarnessKey(out[i].Harness)
	}
	return out
}

// admitsRoleChoices reports whether every named Role is in the Team's plan
// and itself admits the Harness and model chosen for it (ADR-0216), and
// answers the refusal itself. Unlike a choice for the whole Work Item, one a
// Role does not admit is refused and never falls back to its default.
func (s *Server) admitsRoleChoices(w http.ResponseWriter, team string, plan []string, choices work.RoleChoices) bool {
	for _, c := range choices {
		if !slices.Contains(plan, c.Role) {
			operatorError(w, 422, "role_not_in_plan", "Role "+c.Role+" is not in the plan of team "+team+". Its Roles: "+strings.Join(plan, ", ")+".")
			return false
		}
		role := []string{c.Role}
		if c.Harness != "" && !s.admitsTeamHarness(w, team, role, c.Harness) {
			return false
		}
		if c.Model != "" && !s.admitsModel(w, team, role, c.Model) {
			return false
		}
	}
	return true
}

// admitsTeamHarness reports whether a Role of the Team, declared or runtime,
// admits the Harness key, and answers the refusal itself.
func (s *Server) admitsTeamHarness(w http.ResponseWriter, team string, roles []string, key string) bool {
	allowed, runtime := s.runtimeHarnesses(team, roles)
	if !runtime {
		return s.admitsHarness(w, team, roles, key)
	}
	if !slices.Contains(allowed, key) {
		operatorError(w, 422, "harness_not_allowed", "Harness "+key+" is not the Harness of any Role of runtime Team "+team+". Allowed: "+strings.Join(allowed, ", ")+".")
		return false
	}
	return true
}

func (s *Server) runtimeHarnesses(team string, roles []string) ([]string, bool) {
	if _, ok := s.runtimeTeam(team); !ok {
		return nil, false
	}
	var out []string
	for _, role := range roles {
		if h, ok := s.runtimeHarness(team, role); ok && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out, true
}

func (s *Server) admitsHarness(w http.ResponseWriter, team string, roles []string, key string) bool {
	configured := s.OperatorConfig.TeamHarnesses[team]
	listed := false
	allowed := make([]string, 0, len(roles))
	for _, role := range roles {
		h, ok := configured[role]
		if !ok {
			allowed = append(allowed, roleLabel(role)+": none")
			continue
		}
		if h.Admits(key) {
			return true
		}
		listed = listed || h.Allows(key)
		keys := make([]string, 0, len(h.Allowlist()))
		for _, a := range h.Allowlist() {
			keys = append(keys, harnessKeyOf(a.OperatorRoleHarness))
		}
		allowed = append(allowed, roleLabel(role)+": "+strings.Join(keys, ", "))
	}
	if listed {
		operatorError(w, 422, "harness_unqualified", "Harness "+key+" is not qualified. Team "+team+" admits it only as a Role's default Harness, or after it sets allowUnqualifiedHarnesses.")
		return false
	}
	operatorError(w, 422, "harness_not_allowed", "Harness "+key+" is not in the allowlist of any Role of team "+team+". Allowed: "+strings.Join(allowed, "; ")+".")
	return false
}

func (s *Server) admitsModel(w http.ResponseWriter, team string, roles []string, model string) bool {
	allowed := make([]string, 0, len(roles))
	managed := false
	for _, role := range roles {
		var p LLMPolicy
		ok := false
		if s.LLMControl != nil {
			p, ok = s.LLMControl.Policy(team, role)
		}
		if !ok {
			allowed = append(allowed, roleLabel(role)+": none")
			continue
		}
		managed = true
		if slices.Contains(p.Models, model) {
			return true
		}
		allowed = append(allowed, roleLabel(role)+": "+strings.Join(p.Models, ", "))
	}
	if !managed {
		operatorError(w, 422, "model_requires_managed_inference", "Team "+team+" has no managed inference policy, so its Runs call their configured model and an admission cannot choose one.")
		return false
	}
	operatorError(w, 422, "model_not_allowed", "Model "+model+" is not listed by any Role of team "+team+". Allowed: "+strings.Join(allowed, "; ")+".")
	return false
}

func roleLabel(role string) string {
	if role == "" {
		return "(no Role)"
	}
	return role
}

func (s *Server) resolvedRoles(in store.AdmitOperatorWorkItem) []map[string]any {
	out := []map[string]any{}
	if s.Engine == nil {
		return out
	}
	roles, _ := s.Engine.PlanRoles(in.Team)
	selections := s.selections()
	for _, role := range roles {
		choice := in.Roles.For(role)
		harness, model := selections.RoleSelection(in.Team, role).Resolve(cmp.Or(choice.Harness, in.Harness), cmp.Or(choice.Model, in.Model))
		out = append(out, map[string]any{"role": role, "harness": optionalString(harness), "model": optionalString(model)})
	}
	return out
}
