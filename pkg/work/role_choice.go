package work

import (
	"slices"
	"time"
)

// ChosenAgent is the consumer's own agent a choice was made from (ADR-0218).
// Ploeg shows Name to people and keeps Ref as it is.
type ChosenAgent struct {
	Ref  string `json:"ref,omitempty"`
	Name string `json:"name,omitempty"`
}

// RoleChoice is what a person chose for one Role of a Work Item (ADR-0216,
// ADR-0218). A part that is left out follows the Work Item's own request and
// then the Role.
type RoleChoice struct {
	Role    string      `json:"role"`
	Harness string      `json:"harness,omitempty"`
	Model   string      `json:"model,omitempty"`
	Agent   ChosenAgent `json:"agent,omitzero"`
	// Instructions is what a person tells every Run of the Role, beside the
	// Work Item's own text.
	Instructions string `json:"instructions,omitempty"`
	// Skills and Tools are the ids of the skill sources and MCP servers the
	// Role keeps of those its Team was given (ADR-0199). Nil keeps all of
	// them, an empty list none.
	Skills []string `json:"skills,omitzero"`
	Tools  []string `json:"tools,omitzero"`
	// MaxBudgetUSD and MaxMinutes lower what one Run may spend and how long
	// it may work. Zero leaves the Role's own limit.
	MaxBudgetUSD float64 `json:"maxBudgetUsd,omitempty"`
	MaxMinutes   int     `json:"maxMinutes,omitempty"`
	// WhenStuck is what the Role goes on with, once, when a Run of it ends
	// stuck (ADR-0222). It has no WhenStuck of its own, and nil leaves a stuck
	// Run to a person.
	WhenStuck *RoleChoice `json:"whenStuck,omitempty"`
	// Trial is an agent that does the Role's work as well, for a number of
	// tasks, so that people can compare the two (ADR-0224).
	Trial *RoleTrial `json:"trial,omitempty"`
	// RunsOn is where the Role's agent runs: RunsOnOwnComputer, or empty for
	// the cluster (ADR-0232). WhenStuck and Trial have none.
	RunsOn string `json:"runsOn,omitempty"`
}

// RunsOnOwnComputer is a Role whose agent runs on the computer of the person
// the Work Item acts for, closed in as it is on the cluster (ADR-0232).
const RunsOnOwnComputer = "own-computer"

// RoleTrial is a choice that is tried next to the one that stands on a Role.
// It has no WhenStuck and no Trial of its own.
type RoleTrial struct {
	// Ref is the consumer's id of the trial. Every task that is tried under
	// the same Ref counts for the same trial.
	Ref string `json:"ref"`
	// Tasks is how many tasks the trial takes.
	Tasks int `json:"tasks"`
	RoleChoice
}

// Equal reports whether two choices ask for the same.
func (c RoleChoice) Equal(o RoleChoice) bool {
	return c.Role == o.Role && c.Harness == o.Harness && c.Model == o.Model && c.Agent == o.Agent &&
		c.Instructions == o.Instructions && c.MaxBudgetUSD == o.MaxBudgetUSD && c.MaxMinutes == o.MaxMinutes &&
		sameList(c.Skills, o.Skills) && sameList(c.Tools, o.Tools) && sameNext(c.WhenStuck, o.WhenStuck) && sameTrial(c.Trial, o.Trial) &&
		c.RunsOn == o.RunsOn
}

func sameTrial(a, b *RoleTrial) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Ref == b.Ref && a.Tasks == b.Tasks && a.RoleChoice.Equal(b.RoleChoice)
}

func sameNext(a, b *RoleChoice) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func sameList(a, b []string) bool { return (a == nil) == (b == nil) && slices.Equal(a, b) }

// Empty reports whether the choice names a Role and asks for nothing.
func (c RoleChoice) Empty() bool { return c.Equal(RoleChoice{Role: c.Role}) }

// CapUSD is what one Run of the Role may spend when its own cap is roleCap,
// where zero is no cap: the choice only lowers it.
func (c RoleChoice) CapUSD(roleCap float64) float64 { return lowered(roleCap, c.MaxBudgetUSD) }

// Time is how long one Run of the Role may work when its own limit is
// roleTime, where zero is no limit: the choice only lowers it.
func (c RoleChoice) Time(roleTime time.Duration) time.Duration {
	return lowered(roleTime, time.Duration(c.MaxMinutes)*time.Minute)
}

func lowered[T float64 | time.Duration](limit, chosen T) T {
	if limit = max(limit, 0); chosen > 0 && (limit == 0 || chosen < limit) {
		return chosen
	}
	return limit
}

// Keeps reports whether a Run of the Role is given what has this id, by the
// list the choice names for its kind.
func Keeps(chosen []string, id string) bool { return chosen == nil || slices.Contains(chosen, id) }

// RoleChoices holds at most one choice per Role, sorted by Role.
type RoleChoices []RoleChoice

// For returns the choice for role, and the zero choice when it has none.
func (c RoleChoices) For(role string) RoleChoice {
	for _, choice := range c {
		if choice.Role == role {
			return choice
		}
	}
	return RoleChoice{Role: role}
}

// Equal reports whether both hold the same choices in the same order.
func (c RoleChoices) Equal(o RoleChoices) bool { return slices.EqualFunc(c, o, RoleChoice.Equal) }

// WithoutInstructions returns the choices as a record of them keeps them: a
// person's own words stay with the work.
func (c RoleChoices) WithoutInstructions() RoleChoices {
	out := slices.Clone(c)
	for i := range out {
		out[i].Instructions = ""
		if out[i].WhenStuck != nil {
			next := *out[i].WhenStuck
			next.Instructions = ""
			out[i].WhenStuck = &next
		}
		if out[i].Trial != nil {
			trial := *out[i].Trial
			trial.Instructions = ""
			out[i].Trial = &trial
		}
	}
	return out
}

// Tried returns the choices of the version that shows how the trial on role
// does: the tried choice for that Role, and no trial on any Role.
func (c RoleChoices) Tried(role string) RoleChoices {
	out := slices.Clone(c)
	for i := range out {
		if out[i].Role == role && out[i].Trial != nil {
			out[i] = out[i].Trial.RoleChoice
		}
		out[i].Trial = nil
	}
	return slices.DeleteFunc(out, RoleChoice.Empty)
}

// HandOver returns the choices after the agent that role goes on with took
// over, and false when nobody was chosen to.
func (c RoleChoices) HandOver(role string) (RoleChoices, bool) {
	out := slices.Clone(c)
	for i := range out {
		if out[i].Role == role && out[i].WhenStuck != nil {
			out[i] = *out[i].WhenStuck
			return out, true
		}
	}
	return c, false
}

// Sorted returns the choices ordered by Role.
func (c RoleChoices) Sorted() RoleChoices {
	return slices.SortedFunc(slices.Values(c), func(a, b RoleChoice) int {
		switch {
		case a.Role < b.Role:
			return -1
		case a.Role > b.Role:
			return 1
		default:
			return 0
		}
	})
}
