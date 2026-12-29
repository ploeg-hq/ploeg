package httpapi

import (
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/target"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// maxLabelChoices is how many labels one binding may choose for.
const maxLabelChoices = 20

const labelChoiceRule = "holds at most 20 entries, each with a label of 1 to 200 characters that no other entry has and that does not start with " + target.HintPrefix + "; and in each entry, roles "

// validLabelChoices reports whether the choices name each label once. Labels
// that choose a repository are ADR-0038's, so none of them can also choose
// agents.
func validLabelChoices(choices work.LabelChoices) bool {
	for i, line := range choices {
		if strings.TrimSpace(line.Label) == "" || !plainLine(line.Label, maxBindingLabel) || strings.HasPrefix(line.Label, target.HintPrefix) ||
			len(line.Roles) == 0 || !validRoleChoices(line.Roles) ||
			slices.ContainsFunc(choices[:i], func(earlier work.LabelChoice) bool { return work.SameLabel(earlier.Label, line.Label) }) {
			return false
		}
	}
	return len(choices) <= maxLabelChoices
}

func normalLabelChoices(choices work.LabelChoices) work.LabelChoices {
	out := slices.Clone(choices)
	for i := range out {
		out[i].Roles = normalRoleChoices(out[i].Roles)
	}
	return out
}

func labelChoicesJSON(choices work.LabelChoices) []map[string]any {
	out := make([]map[string]any, 0, len(choices))
	for _, line := range choices {
		out = append(out, map[string]any{"label": line.Label, "roles": roleChoicesJSON(line.Roles)})
	}
	return out
}
