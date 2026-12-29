package store

import (
	"encoding/json"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

type storedRoleChoice struct {
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
}

// encodeRoleChoices renders choices as the role_choices column holds them: an
// object with one member per Role, or NULL when there is none.
func encodeRoleChoices(choices work.RoleChoices) ([]byte, error) {
	if len(choices) == 0 {
		return nil, nil
	}
	stored := make(map[string]storedRoleChoice, len(choices))
	for _, c := range choices {
		stored[c.Role] = storedRoleChoice{Harness: c.Harness, Model: c.Model}
	}
	return json.Marshal(stored)
}

func nonNilChoices(choices work.RoleChoices) work.RoleChoices {
	if choices == nil {
		return work.RoleChoices{}
	}
	return choices
}

func decodeRoleChoices(column []byte) (work.RoleChoices, error) {
	if len(column) == 0 {
		return nil, nil
	}
	var stored map[string]storedRoleChoice
	if err := json.Unmarshal(column, &stored); err != nil {
		return nil, err
	}
	choices := make(work.RoleChoices, 0, len(stored))
	for role, c := range stored {
		choices = append(choices, work.RoleChoice{Role: role, Harness: c.Harness, Model: c.Model})
	}
	return choices.Sorted(), nil
}

// roleChoicesFrom and roleChoicesTo wrap a role_choices column in the SQL that
// reads it as a JSON list of OperatorRoleChoice.
const (
	roleChoicesFrom = `COALESCE((SELECT jsonb_agg(jsonb_build_object('role', c.key, 'harness', c.value->'harness', 'model', c.value->'model') ORDER BY c.key)
		FROM jsonb_each(`
	roleChoicesTo = `) c), '[]'::jsonb)`
)

// OperatorRoleChoice is a Work Item's choice for one Role as operator reads
// give it; null leaves that part to the Work Item's harness, the model its
// admission named, and then the Role's default.
type OperatorRoleChoice struct {
	Role    string  `json:"role"`
	Harness *string `json:"harness"`
	Model   *string `json:"model"`
}
