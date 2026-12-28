package worker

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// pathRulesDir is where a repository keeps instructions that hold for some of
// its files. Claude Code reads the folder itself; other harnesses do not.
const pathRulesDir = ".claude/rules"

const (
	maxPathRulesBytes = 12 << 10
	maxPathRuleFront  = 16 << 10
)

// pathRule is one instruction file and the repository files it holds for.
// No patterns means every file.
type pathRule struct {
	File  string
	Paths []string
}

// LoadsPathRules reports whether the configured harness loads pathRulesDir by
// itself when it opens a matching file.
func LoadsPathRules(hc HarnessConfig) bool {
	return hc.Name == "claude-code" || hc.Name == "claude-environment"
}

// readPathRules lists the clone's rules for parts of the repository, sorted by
// file. It reads inside the clone only: a link that leaves it is an error
// scanInstructionFiles already stopped the Run for, and here it is skipped.
func readPathRules(cloneDir string) ([]pathRule, error) {
	repo, err := os.OpenRoot(cloneDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = repo.Close() }()
	var rules []pathRule
	err = fs.WalkDir(repo.FS(), pathRulesDir, func(file string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() || path.Ext(file) != ".md" {
			return nil
		}
		front, err := readFrontMatter(repo, file)
		if err != nil {
			return nil
		}
		rules = append(rules, pathRule{File: file, Paths: rulePatterns(front)})
		return nil
	})
	sort.Slice(rules, func(i, j int) bool { return rules[i].File < rules[j].File })
	return rules, err
}

func readFrontMatter(repo *os.Root, file string) ([]byte, error) {
	f, err := repo.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	head, err := io.ReadAll(io.LimitReader(f, maxPathRuleFront))
	if err != nil {
		return nil, err
	}
	head = bytes.ReplaceAll(head, []byte("\r\n"), []byte("\n"))
	rest, opened := bytes.CutPrefix(head, []byte("---\n"))
	if !opened {
		return nil, nil
	}
	front, _, _ := bytes.Cut(rest, []byte("\n---"))
	return front, nil
}

func rulePatterns(front []byte) []string {
	var fields struct {
		Paths yaml.Node `yaml:"paths"`
	}
	if yaml.Unmarshal(front, &fields) != nil {
		return nil
	}
	var listed []string
	if fields.Paths.Decode(&listed) != nil {
		var one string
		if fields.Paths.Decode(&one) != nil {
			return nil
		}
		listed = strings.Split(one, ",")
	}
	var patterns []string
	for _, p := range listed {
		if p = strings.Join(strings.Fields(p), " "); p != "" {
			patterns = append(patterns, p)
		}
	}
	return patterns
}

// pathRulesSection names each rule with the files it holds for, so an agent
// whose harness does not load them knows which one to open. Above
// maxPathRulesBytes the rest are left to the agent to look up.
func pathRulesSection(rules []pathRule, writes bool) string {
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Rules for parts of this repository\n\n")
	if writes {
		b.WriteString("Your tool does not load these files by itself. Before you change a file, open\nevery rule below whose pattern matches it, and follow it. Do the same for a file\nyou create.\n\n")
	} else {
		b.WriteString("Your tool does not load these files by itself. Open every rule below whose\npattern matches a file under review, and hold the change to it.\n\n")
	}
	for i, r := range rules {
		holdsFor := "every file"
		if len(r.Paths) > 0 {
			holdsFor = "`" + strings.Join(r.Paths, "`, `") + "`"
		}
		line := fmt.Sprintf("- %s: %s\n", r.File, holdsFor)
		if b.Len()+len(line) > maxPathRulesBytes {
			fmt.Fprintf(&b, "- %d more in %s; each names its files under `paths:` at the top.\n", len(rules)-i, pathRulesDir)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}
