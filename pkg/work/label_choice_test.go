package work

import "testing"

func TestTheFirstLabelThatFitsDecidesForTheRolesItNames(t *testing.T) {
	usual := RoleChoices{{Role: "builder", Harness: "openhands"}, {Role: "reviewer", Harness: "openhands"}}
	strong, careful := RoleChoice{Role: "builder", Harness: "codex"}, RoleChoice{Role: "tests", Harness: "goose"}
	lines := LabelChoices{{Label: "payments", Roles: RoleChoices{strong}}, {Label: "security", Roles: RoleChoices{careful}}}
	for name, c := range map[string]struct {
		labels []string
		label  string
		want   RoleChoices
	}{
		"no label":                    {nil, "", usual},
		"another label":               {[]string{"payment"}, "", usual},
		"the first line":              {[]string{"payments"}, "payments", RoleChoices{strong, usual[1]}},
		"both, in the ticket's order": {[]string{"security", "payments"}, "payments", RoleChoices{strong, usual[1]}},
		"other capitals":              {[]string{" Security "}, "security", RoleChoices{usual[0], usual[1], careful}},
	} {
		if got, label := lines.Over(usual, c.labels); !got.Equal(c.want) || label != c.label {
			t.Errorf("%s: %+v by %q, want %+v by %q", name, got, label, c.want, c.label)
		}
	}
	if usual[0].Harness != "openhands" || len(lines[0].Roles) != 1 {
		t.Error("choosing for one ticket changed the choices themselves")
	}
}
