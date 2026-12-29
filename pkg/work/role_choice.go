package work

import "slices"

// RoleChoice is the Harness key and model alias a person chose for one Role
// of a Work Item (ADR-0216). An empty one leaves that part to the Work Item's
// own request and then to the Role's default.
type RoleChoice struct {
	Role    string `json:"role"`
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
}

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
