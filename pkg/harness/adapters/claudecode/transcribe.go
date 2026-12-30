package claudecode

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/transcript"
)

// transcriber records what a session prints about itself in the Run's
// transcript (ADR-0090) and counts its tool calls. Anything it cannot read is
// skipped: the transcript is for people, and a Run never depends on it.
type transcriber struct {
	rec         *transcript.Recorder
	last        transcript.Kind
	toolsByKind map[string]int64
}

func newTranscriber(rec *transcript.Recorder) *transcriber {
	return &transcriber{rec: rec, toolsByKind: map[string]int64{}}
}

// activityEvent is the part of a line of the session's output that says what
// the agent did. A subagent's events name the call that started it as their
// parent. A task_notification says how a call that went on in the background
// ended.
type activityEvent struct {
	Type            string `json:"type"`
	Subtype         string `json:"subtype"`
	ParentToolUseID string `json:"parent_tool_use_id"`
	Message         struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	ToolUseResult json.RawMessage `json:"tool_use_result"`
	ToolUseID     string          `json:"tool_use_id"`
	Status        string          `json:"status"`
	Summary       string          `json:"summary"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type toolInput struct {
	Command      string `json:"command"`
	Description  string `json:"description"`
	FilePath     string `json:"file_path"`
	NotebookPath string `json:"notebook_path"`
	Pattern      string `json:"pattern"`
	Query        string `json:"query"`
	URL          string `json:"url"`
	Skill        string `json:"skill"`
	Prompt       string `json:"prompt"`
	Todos        []struct {
		Content string `json:"content"`
		Status  string `json:"status"`
	} `json:"todos"`
}

// toolResult is Claude Code's own account of a finished call: the hunks of an
// edit, the content of a new file, or that the call goes on in the background.
type toolResult struct {
	Type             string      `json:"type"`
	FilePath         string      `json:"filePath"`
	Content          string      `json:"content"`
	StructuredPatch  []patchHunk `json:"structuredPatch"`
	IsAsync          bool        `json:"isAsync"`
	BackgroundTaskID string      `json:"backgroundTaskId"`
}

type patchHunk struct {
	OldStart int      `json:"oldStart"`
	Lines    []string `json:"lines"`
}

func (t *transcriber) record(line []byte) {
	var e activityEvent
	_ = json.Unmarshal(line, &e)
	var blocks []contentBlock
	_ = json.Unmarshal(e.Message.Content, &blocks)
	switch e.Type {
	case "assistant":
		for _, b := range blocks {
			t.did(b, e.ParentToolUseID != "")
		}
	case "user":
		for _, b := range blocks {
			if b.Type == "tool_result" {
				t.returned(b, e.ToolUseResult)
			}
		}
	case "system":
		if e.Subtype == "task_notification" && e.ToolUseID != "" {
			t.finished(e.ToolUseID, e.Status != "completed", e.Summary)
		}
	}
}

// did records one block of a model's answer. What a subagent says goes to the
// agent that started it, which gets its report as the result of that call.
func (t *transcriber) did(b contentBlock, subagent bool) {
	switch {
	case b.Type == "tool_use":
		t.called(b)
	case subagent:
	case b.Type == "text" && b.Text != "":
		t.rec.Message(t.apart(transcript.KindMessage) + b.Text)
	case b.Type == "thinking" && b.Thinking != "":
		t.rec.Thought(t.apart(transcript.KindThought) + b.Thinking)
	}
}

// apart is what keeps two whole texts of one kind from running together: the
// Recorder joins what follows each other as the chunks of one text.
func (t *transcriber) apart(kind transcript.Kind) string {
	follows := t.last == kind
	t.last = kind
	if follows {
		return "\n\n"
	}
	return ""
}

func (t *transcriber) called(b contentBlock) {
	t.last = transcript.KindToolCall
	var in toolInput
	_ = json.Unmarshal(b.Input, &in)
	kind := toolKind(b.Name)
	t.toolsByKind[kind]++
	if b.Name == "TodoWrite" {
		steps := make([]transcript.Step, 0, len(in.Todos))
		for _, todo := range in.Todos {
			steps = append(steps, transcript.Step{Content: strings.TrimSpace(todo.Content), Status: todo.Status})
		}
		t.rec.Plan(steps)
	}
	title := b.Name
	if kind == "execute" || kind == "think" {
		title = cmp.Or(in.Description, title)
	}
	path := cmp.Or(in.FilePath, in.NotebookPath)
	ev := transcript.ToolEvent{ID: b.ID, Tool: b.Name, Title: title, Kind: kind, Status: "in_progress",
		Input: cmp.Or(in.Command, path, in.Pattern, in.Query, in.URL, in.Skill, in.Prompt, string(b.Input))}
	if path != "" {
		ev.Paths = []string{path}
	}
	t.rec.Tool(ev)
}

func (t *transcriber) returned(b contentBlock, raw json.RawMessage) {
	var result toolResult
	_ = json.Unmarshal(raw, &result)
	if result.IsAsync || result.BackgroundTaskID != "" {
		return
	}
	t.finished(b.ToolUseID, b.IsError, cmp.Or(renderChange(result), resultText(b.Content)))
}

func (t *transcriber) finished(id string, failed bool, output string) {
	t.last = transcript.KindToolOutput
	status := "completed"
	if failed {
		status = "failed"
	}
	t.rec.Tool(transcript.ToolEvent{ID: id, Status: status})
	t.rec.ToolOutput(id, output)
}

func (t *transcriber) toolCalls() *int64 {
	var calls int64
	for _, n := range t.toolsByKind {
		calls += n
	}
	return &calls
}

func toolKind(name string) string {
	switch name {
	case "Read", "Skill":
		return "read"
	case "Edit", "Write", "NotebookEdit":
		return "edit"
	case "Bash", "Monitor":
		return "execute"
	case "Grep", "Glob":
		return "search"
	case "WebFetch", "WebSearch":
		return "fetch"
	case "Agent", "Task", "TodoWrite":
		return "think"
	}
	return "other"
}

func resultText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) != nil {
		var blocks []contentBlock
		_ = json.Unmarshal(content, &blocks)
		var texts []string
		for _, b := range blocks {
			if b.Text != "" {
				texts = append(texts, b.Text)
			}
		}
		text = strings.Join(texts, "\n")
	}
	return strings.TrimSuffix(strings.TrimPrefix(text, "<tool_use_error>"), "</tool_use_error>")
}

// renderChange shows the lines an edit changed the way the transcript of an
// ACP agent does, or nothing when the call changed no file.
func renderChange(r toolResult) string {
	what, hunks := "edit ", r.StructuredPatch
	if r.Type == "create" {
		what, hunks = "new file ", []patchHunk{{OldStart: 1, Lines: addedLines(r.Content)}}
	}
	if len(hunks) == 0 {
		return ""
	}
	shown := []string{what + r.FilePath}
	for _, h := range hunks {
		shown = append(shown, h.render())
	}
	return strings.Join(shown, "\n")
}

func addedLines(content string) []string {
	var added []string
	for line := range strings.Lines(content) {
		added = append(added, "+"+strings.TrimSuffix(line, "\n"))
	}
	return added
}

func (h patchHunk) render() string {
	var changed []string
	removed, added, unchangedBefore := 0, 0, 0
	for _, l := range h.Lines {
		switch {
		case strings.HasPrefix(l, "-"):
			removed++
		case strings.HasPrefix(l, "+"):
			added++
		default:
			if len(changed) == 0 {
				unchangedBefore++
			}
			continue
		}
		changed = append(changed, l)
	}
	header := fmt.Sprintf("@@ line %d: -%d +%d @@", h.OldStart+unchangedBefore, removed, added)
	return strings.Join(append([]string{header}, changed...), "\n")
}
