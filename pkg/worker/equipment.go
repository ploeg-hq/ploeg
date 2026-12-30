package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/agentserver"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/claudeenv"
	"github.com/ploeg-hq/ploeg/pkg/harness/claudeplugins"
	"github.com/ploeg-hq/ploeg/pkg/harness/skills"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const skillFileName = "SKILL.md"

// RepositoryReads is what a harness takes from the clone by itself, as
// TestHarnessDelivery shows for each: the directories whose skills it offers
// and the root instruction files it hands to the model, of which it reads the
// first that exists.
type RepositoryReads struct {
	SkillDirs    []string
	Instructions []string
}

// ReadsFromRepository names what the configured harness takes from the clone.
// It is empty for a program Ploeg does not know: exec, a custom ACP command,
// and a profile whose generated configuration a Team replaced. A Run with
// Team plugins does not load the clone's skills either (ADR-0139).
func ReadsFromRepository(hc HarnessConfig) RepositoryReads {
	agents := []string{"AGENTS.md"}
	switch hc.Name {
	case "", "openhands", agentserver.Name:
		return RepositoryReads{SkillDirs: []string{skills.CanonicalDir, ".openhands/skills"}, Instructions: agents}
	case "claude-code":
		return RepositoryReads{SkillDirs: []string{".claude/skills"}, Instructions: []string{"CLAUDE.md", ".claude/CLAUDE.md"}}
	case "acp":
		if hc.ACP.ConfigJSON != "" {
			return RepositoryReads{}
		}
		switch hc.ACP.Profile {
		case "openhands":
			return RepositoryReads{SkillDirs: []string{skills.CanonicalDir, ".openhands/skills"}, Instructions: agents}
		case "goose":
			return RepositoryReads{SkillDirs: []string{skills.CanonicalDir, ".claude/skills"}, Instructions: agents}
		case "hermes":
			return RepositoryReads{SkillDirs: []string{skills.CanonicalDir}, Instructions: []string{".hermes.md", "AGENTS.md"}}
		case "", "opencode", "qwen-code", "pi", "codex":
			return RepositoryReads{SkillDirs: []string{skills.CanonicalDir}, Instructions: agents}
		}
	}
	return RepositoryReads{}
}

type runEquipment struct {
	reads        RepositoryReads
	cloneDir     string
	instructions []work.InstructionFile
	rulesTold    bool
	ploeg        []skills.Skill
	registry     []work.EquippedSkill
	plugins      []claudeplugins.Result
}

func (r runEquipment) startedWith(harnessName string, tools []work.EquippedTool) *work.RunEquipment {
	if harnessName == claudeenv.Name {
		return nil
	}
	var e work.RunEquipment
	for _, s := range r.ploeg {
		digest := sha256.Sum256(s.Content)
		e.Skills = append(e.Skills, work.EquippedSkill{Name: s.Name, Source: work.SkillFromPloeg, Digest: "sha256:" + hex.EncodeToString(digest[:])})
	}
	e.Skills = append(e.Skills, r.registry...)
	for _, p := range r.plugins {
		if p.Refused != "" {
			continue
		}
		e.Plugins = append(e.Plugins, work.EquippedPlugin{Name: p.Name, Version: p.Version})
		e.Skills = append(e.Skills, pluginSkills(p)...)
	}
	if len(e.Plugins) == 0 {
		e.Skills = append(e.Skills, repositorySkills(r.instructions, r.reads.SkillDirs)...)
	}
	if harnessName != "exec" {
		e.Tools = tools
	}
	e.Instructions = r.instructionPaths()
	bounded := e.Bounded()
	return &bounded
}

func (r runEquipment) instructionPaths() []string {
	var paths []string
	for _, name := range r.reads.Instructions {
		if info, err := os.Stat(filepath.Join(r.cloneDir, name)); err == nil && info.Mode().IsRegular() {
			paths = append(paths, name)
			break
		}
	}
	if !r.rulesTold {
		return paths
	}
	for _, f := range r.instructions {
		if strings.HasPrefix(f.Path, pathRulesDir+"/") && path.Ext(f.Path) == ".md" {
			paths = append(paths, f.Path)
		}
	}
	return paths
}

func repositorySkills(files []work.InstructionFile, dirs []string) []work.EquippedSkill {
	var out []work.EquippedSkill
	for _, dir := range dirs {
		for _, f := range files {
			rel, inside := strings.CutPrefix(f.Path, dir+"/")
			name, file, nested := strings.Cut(rel, "/")
			if !inside || !nested || file != skillFileName {
				continue
			}
			known := slices.ContainsFunc(out, func(s work.EquippedSkill) bool { return s.Name == name })
			if !known {
				out = append(out, work.EquippedSkill{Name: name, Source: work.SkillFromRepository, From: dir, Digest: "sha256:" + f.SHA256})
			}
		}
	}
	return out
}

func pluginSkills(p claudeplugins.Result) []work.EquippedSkill {
	found, err := filepath.Glob(filepath.Join(p.Dir, "skills", "*", skillFileName))
	if err != nil {
		return nil
	}
	out := make([]work.EquippedSkill, 0, len(found))
	for _, file := range found {
		out = append(out, work.EquippedSkill{Name: filepath.Base(filepath.Dir(file)), Source: work.SkillFromPlugin, From: p.Name})
	}
	return out
}
