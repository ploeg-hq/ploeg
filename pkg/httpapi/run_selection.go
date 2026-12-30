package httpapi

import (
	"github.com/ploeg-hq/ploeg/pkg/store"
)

// RunSelections resolves what each Role may run and call from the chart's
// Harness configuration and the managed inference policies (ADR-0098,
// ADR-0103). The Shift engine stores the result on every pending Run.
type RunSelections struct {
	Harnesses TeamHarnesses
	LLM       *LLMControl
	// Runtime is the Harness a runtime Team's Role runs on (ADR-0198);
	// its Runs store it, so only that Harness's pool claims them.
	Runtime func(team, role string) (string, bool)
	// OwnComputer reports whether the Role's person may do its work on their
	// own computer (ADR-0230). Nil offers that to nobody.
	OwnComputer func(team, role string) bool
	// Computer names the Harness keys of the Role whose Run pod its person may
	// run on their own computer (ADR-0232). Nil names none.
	Computer func(team, role string) []string
}

// RoleSelection is the Harness keys an admission may give the Role, the
// models its policy lists, and both defaults.
func (r RunSelections) RoleSelection(team, role string) store.RoleSelection {
	sel := r.configured(team, role)
	if r.OwnComputer != nil && r.OwnComputer(team, role) {
		sel.Harnesses = append(sel.Harnesses, store.HarnessOwnComputer)
		sel.ClientCarried = append(sel.ClientCarried, store.HarnessOwnComputer)
	}
	if r.Computer != nil {
		sel.OwnComputer = r.Computer(team, role)
	}
	r.addModels(&sel, team, role)
	return sel
}

func (r RunSelections) configured(team, role string) store.RoleSelection {
	var sel store.RoleSelection
	if r.Runtime != nil {
		if key, ok := r.Runtime(team, role); ok {
			sel.DefaultHarness, sel.Harnesses = key, []string{key}
			return sel
		}
	}
	if h, ok := r.Harnesses[team][role]; ok {
		sel.DefaultHarness = h.DefaultKey()
		switch {
		case h.RoutineCarried():
			sel.RoutineCarried = []string{h.DefaultKey()}
		case h.ClientCarried():
			sel.ClientCarried = []string{h.DefaultKey()}
		}
		for _, a := range h.Allowlist() {
			if key := harnessKeyOf(a.OperatorRoleHarness); h.Admits(key) {
				sel.Harnesses = append(sel.Harnesses, key)
			}
		}
	}
	return sel
}

func (r RunSelections) addModels(sel *store.RoleSelection, team, role string) {
	if r.LLM != nil {
		if p, ok := r.LLM.Policy(team, role); ok {
			sel.Models = append([]string{}, p.Models...)
			sel.DefaultModel = p.Default()
		}
	}
}
