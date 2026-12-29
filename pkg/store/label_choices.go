package store

import (
	"encoding/json"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// storedLabelChoice keeps a line's choices as the two columns of a binding's
// own choices do. The whole line stays out of reach of dashboards, so its
// instructions stand beside them.
type storedLabelChoice struct {
	Label        string          `json:"label"`
	Choices      json.RawMessage `json:"choices"`
	Instructions json.RawMessage `json:"instructions,omitempty"`
}

func encodeLabelChoices(choices work.LabelChoices) ([]byte, error) {
	if len(choices) == 0 {
		return nil, nil
	}
	stored := make([]storedLabelChoice, 0, len(choices))
	for _, line := range choices {
		roles, err := encodeRoleChoices(line.Roles)
		if err != nil {
			return nil, err
		}
		stored = append(stored, storedLabelChoice{Label: line.Label, Choices: roles.choices, Instructions: roles.instructions})
	}
	return json.Marshal(stored)
}

func decodeLabelChoices(raw []byte) (work.LabelChoices, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var stored []storedLabelChoice
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, err
	}
	out := make(work.LabelChoices, 0, len(stored))
	for _, line := range stored {
		roles, err := storedChoices{choices: line.Choices, instructions: line.Instructions}.decode()
		if err != nil {
			return nil, err
		}
		out = append(out, work.LabelChoice{Label: line.Label, Roles: roles})
	}
	return out, nil
}
