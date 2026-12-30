package work

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SkillSource says who put a skill in front of a Run's agent.
type SkillSource string

// The sources of a skill.
const (
	SkillFromPloeg      SkillSource = "ploeg"
	SkillFromRegistry   SkillSource = "registry"
	SkillFromPlugin     SkillSource = "plugin"
	SkillFromRepository SkillSource = "repository"
)

// ToolSource says which connection gives a Run's agent a set of tools.
type ToolSource string

// The sources of a set of tools.
const (
	ToolsFromRegistry ToolSource = "registry"
	ToolsFromGateway  ToolSource = "gateway"
)

const (
	maxEquippedSkills       = 200
	maxEquippedTools        = 100
	maxEquippedPlugins      = 50
	maxEquippedInstructions = 200
	maxEquippedTextBytes    = 256
)

// RunEquipment is what a Run's agent was given to work with when its prompt
// started (ADR-0225). It says what was offered, never what the agent opened
// or called. Omitted counts the entries left out over the bounds.
type RunEquipment struct {
	Skills       []EquippedSkill  `json:"skills"`
	Tools        []EquippedTool   `json:"tools"`
	Plugins      []EquippedPlugin `json:"plugins"`
	Instructions []string         `json:"instructions"`
	Omitted      int              `json:"omitted"`
}

// EquippedSkill is one skill a Run's agent could open. From is the key of the
// registry bundle, the name of the plugin or the repository directory it came
// from. Digest tells two versions of a skill with one name apart.
type EquippedSkill struct {
	Name   string      `json:"name"`
	Source SkillSource `json:"source"`
	From   string      `json:"from,omitempty"`
	Digest string      `json:"digest,omitempty"`
}

// EquippedTool is one set of tools a Run's agent was connected to: a
// registered MCP server by its key, or an access group of the model gateway.
type EquippedTool struct {
	Name   string     `json:"name"`
	Source ToolSource `json:"source"`
}

// EquippedPlugin is one Claude Code plugin loaded into a Run.
type EquippedPlugin struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// Bounded returns e with every entry outside the published bounds left out
// and counted in Omitted. Its lists are never nil.
func (e RunEquipment) Bounded() RunEquipment {
	out := RunEquipment{Omitted: max(e.Omitted, 0)}
	out.Skills = keepBounded(e.Skills, maxEquippedSkills, &out.Omitted, func(s EquippedSkill) bool {
		return equippedName(s.Name) && equippedDetail(s.From) && equippedDetail(s.Digest) && s.Source.known()
	})
	out.Tools = keepBounded(e.Tools, maxEquippedTools, &out.Omitted, func(t EquippedTool) bool {
		return equippedName(t.Name) && t.Source.known()
	})
	out.Plugins = keepBounded(e.Plugins, maxEquippedPlugins, &out.Omitted, func(p EquippedPlugin) bool {
		return equippedName(p.Name) && equippedDetail(p.Version)
	})
	out.Instructions = keepBounded(e.Instructions, maxEquippedInstructions, &out.Omitted, equippedName)
	return out
}

func (s SkillSource) known() bool {
	switch s {
	case SkillFromPloeg, SkillFromRegistry, SkillFromPlugin, SkillFromRepository:
		return true
	}
	return false
}

func (s ToolSource) known() bool { return s == ToolsFromRegistry || s == ToolsFromGateway }

func keepBounded[T any](in []T, most int, omitted *int, fits func(T) bool) []T {
	out := make([]T, 0, min(len(in), most))
	for _, v := range in {
		if len(out) == most || !fits(v) {
			*omitted++
			continue
		}
		out = append(out, v)
	}
	return out
}

func equippedName(s string) bool { return strings.TrimSpace(s) != "" && equippedDetail(s) }

func equippedDetail(s string) bool {
	return len(s) <= maxEquippedTextBytes && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}
