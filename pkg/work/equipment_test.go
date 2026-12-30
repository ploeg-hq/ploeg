package work

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEquipmentKeepsWhatFitsItsBoundsAndCountsTheRest(t *testing.T) {
	many := make([]string, maxEquippedInstructions+3)
	for i := range many {
		many[i] = "AGENTS.md"
	}
	got := RunEquipment{
		Skills: []EquippedSkill{
			{Name: "house-style", Source: SkillFromRegistry, From: "house"},
			{Name: " ", Source: SkillFromPloeg},
			{Name: "unknown-source", Source: "elsewhere"},
			{Name: strings.Repeat("a", maxEquippedTextBytes+1), Source: SkillFromPloeg},
			{Name: "line\nbreak", Source: SkillFromRepository},
			{Name: "nul", Source: SkillFromRepository, From: "\x00"},
		},
		Tools:        []EquippedTool{{Name: "tracker", Source: ToolsFromRegistry}, {Name: "tracker"}},
		Plugins:      []EquippedPlugin{{Name: "atelier", Version: "1.2.0"}, {Name: "\xff"}},
		Instructions: many,
		Omitted:      -4,
	}.Bounded()
	if len(got.Skills) != 1 || got.Skills[0].Name != "house-style" || len(got.Tools) != 1 || len(got.Plugins) != 1 || len(got.Instructions) != maxEquippedInstructions {
		t.Fatalf("kept %+v", got)
	}
	if got.Omitted != 5+1+1+3 {
		t.Fatalf("omitted = %d, want 10", got.Omitted)
	}
}

func TestEmptyEquipmentIsEmptyListsInJSON(t *testing.T) {
	body, err := json.Marshal(RunEquipment{}.Bounded())
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"skills":[],"tools":[],"plugins":[],"instructions":[],"omitted":0}`; string(body) != want {
		t.Fatalf("got %s, want %s", body, want)
	}
}
