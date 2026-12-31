package transcript

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Symptom is what the output of a tool call shows went wrong, from a fixed
// list, so it can be counted and holds none of the output itself.
type Symptom string

const (
	SymptomInvalidArguments Symptom = "invalid_arguments"
	SymptomUnknownTool      Symptom = "unknown_tool"
	SymptomCommandNotFound  Symptom = "command_not_found"
	SymptomMissingFile      Symptom = "missing_file"
	SymptomEditMismatch     Symptom = "edit_mismatch"
	SymptomDenied           Symptom = "denied"
	SymptomNoRoute          Symptom = "no_route"
	SymptomTimedOut         Symptom = "timed_out"
)

// Symptoms are the symptoms a call can have, in the order they are looked for.
func Symptoms() []Symptom {
	out := make([]Symptom, len(symptomSigns))
	for i, s := range symptomSigns {
		out[i] = s.symptom
	}
	return out
}

var symptomSigns = []struct {
	symptom Symptom
	sign    *regexp.Regexp
}{
	{SymptomUnknownTool, regexp.MustCompile(`(?i)no such tool available|tool '[^']{1,80}' not found|unknown tool|model tried to call unavailable tool`)},
	{SymptomInvalidArguments, regexp.MustCompile(`(?i)error validating tool|inputvalidationerror|extra inputs are not permitted|invalid arguments|invalid tool parameters|params must have required|missing required (parameter|argument|field)|unexpected parameter|called with invalid`)},
	{SymptomEditMismatch, regexp.MustCompile(`(?i)no replacement was performed|string to replace not found|could not find old|oldstring not found|old_str(ing)? (was )?not found|did not appear verbatim|found multiple (matches|occurrences)|found \d+ matches of the string|multiple occurrences of old|file has (not been read|been modified)`)},
	{SymptomCommandNotFound, regexp.MustCompile(`(?i)command not found|executable file not found|(^|\n)[^\n]{0,80}: \d+: [^\n]{1,80}: not found`)},
	{SymptomNoRoute, regexp.MustCompile(`(?i)could not resolve (host|proxy)|name or service not known|temporary failure in name resolution|getaddrinfo|connection refused|network is unreachable|no route to host|connect tunnel failed|econnrefused|enotfound`)},
	{SymptomTimedOut, regexp.MustCompile(`(?i)timed out|timeout (of|after|exceeded)|deadline exceeded|no new output after`)},
	{SymptomDenied, regexp.MustCompile(`(?i)permission denied|operation not permitted|permission to use|was blocked|not allowed|requires approval|rejected (by|the)|read-only file system|\b403 forbidden`)},
	{SymptomMissingFile, regexp.MustCompile(`(?i)no such file or directory|file does not exist|file not found|enoent|path does not exist|does not exist\. please provide|invalid .{0,2}path.{0,2} parameter`)},
}

var exitCodeLines = regexp.MustCompile(`(?mi)^(?:\[|❌ |✅ |- \*\*)?(?:(?:the )?(?:command|process) (?:completed|finished|exited) with )?exit[ _]code:?(?:\*\*)? (-?\d{1,3})(?:\.?\])?$` +
	`|^(?:command|process) exited with code (-?\d{1,3})$`)

// errorReach is how far from the start or the end of an output its error
// stands. What a long output says in between is mostly about something else.
const errorReach = 768

// symptomOf is the first symptom output shows, or none.
func symptomOf(output string) Symptom {
	if len(output) > 2*errorReach {
		output = output[:errorReach] + "\n" + output[len(output)-errorReach:]
	}
	for _, s := range symptomSigns {
		if s.sign.MatchString(output) {
			return s.symptom
		}
	}
	return ""
}

// exitCodeOf is the exit code on the last line of output that a harness, not
// the command, wrote to tell it, or nil when there is none.
func exitCodeOf(output string) *int {
	found := exitCodeLines.FindAllStringSubmatch(output, -1)
	if len(found) == 0 {
		return nil
	}
	last := found[len(found)-1]
	code, err := strconv.Atoi(last[1] + last[2])
	if err != nil {
		return nil
	}
	return &code
}

var programs = strings.Fields(`
	apt apk artisan awk bash bat bc bun bundle cargo cat cd chmod chown chromium column composer convert cp curl cut date deno
	diff dig docker dotnet du echo env eslint export fd ffmpeg file find gh git glab go gofmt gradle grep head helm hexdump id
	java jest jq just kubectl less ls lsof make man md5sum mise mkdir moon mv mvn mysql nc node npm npx nslookup openspec patch
	pdftotext perl php phpstan phpunit pest ping pint pip pip3 playwright pnpm prettier printf ps psql pwd pytest python python3
	readlink realpath redis-cli rg rm rsync ruby ruff rustc sed sh sha256sum sleep sort source sqlite3 ssh stat tail tar tee
	test timeout touch tr tree tsc uname uniq unzip uv uvx vim vitest wc wget which xargs xmllint xxd yarn yq zip zsh`)

func known(program string) string {
	if slices.Contains(programs, program) {
		return program
	}
	return ProgramOther
}

var missingPrograms = regexp.MustCompile(`(?m)([^\s:]+): (?:command )?not found\s*$`)

// missingOf is the program an output says is not installed.
func missingOf(output string) string {
	found := missingPrograms.FindStringSubmatch(output)
	if found == nil {
		return ""
	}
	return known(path.Base(found[1]))
}

var (
	commandBreaks = regexp.MustCompile(`&&|\|\||[;\n]`)
	shellWrapper  = regexp.MustCompile(`^(?:/\S*/)?(?:ba|z|da)?sh -l?c ["']`)
)

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=\S*$`)

// ProgramOther stands for a program that is not on the list Program knows.
const ProgramOther = "other"

// Program is the program a shell command runs first, after the directory it
// changes to, the variables it sets and the wrapper it starts under. A program
// Ploeg does not know is ProgramOther, so no text of a command gets through.
func Program(command string) string {
	command = shellWrapper.ReplaceAllString(strings.TrimSpace(command), "")
	for _, part := range commandBreaks.Split(command, -1) {
		words := strings.Fields(strings.TrimLeft(strings.TrimSpace(part), "("))
		for len(words) > 0 && (assignment.MatchString(words[0]) || slices.Contains([]string{"sudo", "exec", "time", "nohup", "command"}, words[0])) {
			words = words[1:]
		}
		if len(words) > 2 && words[0] == "timeout" {
			words = words[2:]
		}
		if len(words) == 0 || slices.Contains([]string{"cd", "export", "set", "source", "pwd"}, words[0]) {
			continue
		}
		return known(path.Base(strings.Trim(words[0], `"'()`)))
	}
	return ""
}

var (
	toolNames    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:/-]{0,95}$`)
	titledNames  = regexp.MustCompile(`^(terminal|patch|process|memory|todo|[a-z]+(?:_[a-z]+)+): `)
	resultNames  = regexp.MustCompile(`\ATool: ([a-z_]+)\n`)
	skillNames   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$`)
	skillFiles   = regexp.MustCompile(`(?:^|/)skills/(?:[^/\s]+/)*([^/\s]+)/SKILL\.md\b`)
	skillTools   = []string{"Skill", "skill", "invoke_skill", "load_skill", "use_skill", "skill_view"}
	kindsOfTools = map[string][]string{
		toolKindExecute: {"shell", "bash", "terminal", "Bash", "Shell", "exec_command", "run_shell_command"},
		"edit":          {"edit", "write", "patch", "write_file"},
		"read":          {"read", "tree", "analyze", "read_image", "read_file", "load_skill", "skill", "Skill"},
	}
)

// KindOfTool is the kind of a tool whose harness names it but does not say what
// it does, or "" for a tool Ploeg does not know.
func KindOfTool(name string) string {
	for kind, names := range kindsOfTools {
		if slices.Contains(names, name) {
			return kind
		}
	}
	return ""
}

// toolOf is the name of e's tool. A harness that gives no name announces the
// call with the name as its title, or in front of it. A command as title is no
// name, so a call that runs one takes only the names shells have.
func toolOf(e Entry) string {
	name := e.Tool
	if name == "" {
		name = e.Title
		if found := titledNames.FindStringSubmatch(e.Title); found != nil {
			name = found[1]
		}
		if e.ToolKind == toolKindExecute && KindOfTool(name) != toolKindExecute {
			return ""
		}
	}
	if !toolNames.MatchString(name) {
		return ""
	}
	return name
}

// CallReader is the version of what Calls makes of a transcript. Raise it when
// Calls reads the same entries differently: ploegd then reads the transcripts
// it already has again.
const CallReader = 1

// Call is one tool call of a Run without its text: which tool, how long it
// took and what went wrong. Missing is the program its output says is not
// installed, which a command can end well in spite of. Fields are empty where
// an entry did not say.
type Call struct {
	ID          string
	Seq         int64
	StartedAt   time.Time
	FinishedAt  time.Time
	Tool        string
	Kind        string
	Program     string
	Missing     string
	Skill       string
	Status      string
	ExitCode    *int
	Symptom     Symptom
	OutputBytes int64

	// told is set when the harness said how long the call worked.
	told bool
}

// Failure says why a call did not do what the agent asked: its symptom, else
// nonzero_exit for a command that ran and ended so, else other. It is empty
// for a call that went well or still works. A command that found nothing to
// report often ends with 1, so nonzero_exit alone is no fault of the agent. A
// missing program counts too where the harness did not say how a command ended.
func (c Call) Failure() string {
	ended := c.ExitCode != nil && *c.ExitCode != 0
	missing := c.ExitCode == nil && c.Symptom == SymptomCommandNotFound
	switch {
	case c.Status != "failed" && !ended && !missing:
		return ""
	case c.Symptom != "":
		return string(c.Symptom)
	case ended:
		return "nonzero_exit"
	}
	return "other"
}

// Calls are the tool calls entries tell of, in the order they began. An entry
// adds what it knows to its call, so the entries of one call may come in
// several batches and Merge joins the results.
func Calls(entries []Entry) []Call {
	byID := map[string]int{}
	var calls []Call
	for _, e := range entries {
		if e.ToolCallID == "" || e.Kind != KindToolCall && e.Kind != KindToolOutput {
			continue
		}
		next := callOf(e)
		at, known := byID[e.ToolCallID]
		if !known {
			byID[e.ToolCallID] = len(calls)
			calls = append(calls, next)
			continue
		}
		calls[at] = calls[at].Merge(next)
	}
	return calls
}

func callOf(e Entry) Call {
	c := Call{ID: e.ToolCallID, Seq: e.Seq, StartedAt: e.At}
	if e.Kind == KindToolOutput {
		c.Symptom, c.ExitCode = symptomOf(e.Text), exitCodeOf(e.Text)
		if c.Symptom == SymptomCommandNotFound {
			c.Missing = missingOf(e.Text)
		}
		c.OutputBytes = max(e.Size, int64(len(e.Text)))
		if found := resultNames.FindStringSubmatch(e.Text); found != nil {
			c.Tool = found[1]
		}
		return c
	}
	c.Tool, c.Kind, c.Status, c.ExitCode = toolOf(e), e.ToolKind, e.Status, e.ExitCode
	if c.Kind == "" {
		c.Kind = KindOfTool(c.Tool)
	}
	if c.Status == "completed" || c.Status == "failed" {
		c.FinishedAt = e.At
		if e.TookMS > 0 {
			c.StartedAt, c.told = e.At.Add(-time.Duration(e.TookMS)*time.Millisecond), true
		}
	}
	if c.Kind == toolKindExecute {
		c.Program = Program(commandOf(e, c.Tool))
	}
	c.Skill = skillOpened(e, c.Tool)
	return c
}

func commandOf(e Entry, tool string) string {
	command := e.Input
	if command == "" {
		command = strings.TrimPrefix(e.Title, tool+": ")
	}
	if command == tool || strings.HasPrefix(command, "{") {
		return ""
	}
	return command
}

func skillOpened(e Entry, tool string) string {
	name := ""
	if slices.Contains(skillTools, tool) {
		name = strings.TrimSpace(e.Input)
		var input struct{ Name, Skill string }
		if json.Unmarshal([]byte(e.Input), &input) == nil {
			name = input.Name + input.Skill
		}
		if name == "" {
			name = strings.TrimPrefix(e.Title, tool+": ")
		}
	}
	for _, place := range append([]string{e.Input}, e.Paths...) {
		if found := skillFiles.FindStringSubmatch(place); name == "" && found != nil {
			name = found[1]
		}
	}
	if name == tool || !skillNames.MatchString(name) {
		return ""
	}
	return name
}

// Merge is c with what a later entry of the same call adds. A call starts when
// it begins to work: some harnesses announce it while the model still writes
// its arguments.
func (c Call) Merge(later Call) Call {
	if later.told || !c.told && c.Status == "pending" && later.Status == "in_progress" {
		c.StartedAt, c.told = later.StartedAt, later.told
	}
	if !later.FinishedAt.IsZero() {
		c.FinishedAt = later.FinishedAt
	}
	keep := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	if c.Tool == "" {
		c.Tool = later.Tool
	}
	keep(&c.Kind, later.Kind)
	keep(&c.Program, later.Program)
	keep(&c.Missing, later.Missing)
	keep(&c.Skill, later.Skill)
	keep(&c.Status, later.Status)
	if later.ExitCode != nil {
		c.ExitCode = later.ExitCode
	}
	if later.Symptom != "" {
		c.Symptom = later.Symptom
	}
	c.OutputBytes = max(c.OutputBytes, later.OutputBytes)
	return c
}
