// Package runname names a Run the way a person reads it: its Role, the agent
// that does it and its number. A forge shows this name as the author of what
// the Run opened and pushed, and Ploeg's report on a pull request repeats it.
package runname

import (
	"regexp"
	"strconv"
	"strings"
)

// Ploeg is the name of an account Ploeg acts as for every Run, and starts the
// name of an account made for one Run.
const Ploeg = "Ploeg"

const separator = " · "

// Run is what a name says of a Run. Harness and Profile are the keys its
// worker claimed with; either may be empty.
type Run struct {
	ID               int64
	Role             string
	Harness, Profile string
}

var agents = map[string]string{
	"claude-code":            "Claude Code",
	"claude-environment":     "Claude Code",
	"openhands":              "OpenHands",
	"openhands-agent-server": "OpenHands",
	"opencode":               "OpenCode",
	"qwen-code":              "Qwen Code",
	"goose":                  "Goose",
	"pi":                     "Pi",
	"codex":                  "Codex",
	"hermes":                 "Hermes",
}

// Agent is the name of the agent that does the Run, and "" when it is not
// known. An agent Ploeg has no name for goes by its key.
func (r Run) Agent() string {
	key := r.Harness
	if key == "acp" || key == "exec" {
		key = r.Profile
	}
	if name, ok := agents[key]; ok {
		return name
	}
	return key
}

// String is the Run's name, for example "builder · Claude Code · run 273".
func (r Run) String() string {
	var parts []string
	for _, part := range []string{r.Role, r.Agent()} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(append(parts, "run "+strconv.FormatInt(r.ID, 10)), separator)
}

// Account is the name of the forge account made for the Run alone, for
// example "Ploeg builder · Claude Code · run 273".
func (r Run) Account() string { return Ploeg + " " + r.String() }

var account = regexp.MustCompile(`^` + Ploeg + ` (?:.+` + separator + `)?run ([0-9]+)$`)

// OfAccount returns the number of the Run whose Account name is, and false
// for any other name.
func OfAccount(name string) (string, bool) {
	m := account.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return m[1], true
}
