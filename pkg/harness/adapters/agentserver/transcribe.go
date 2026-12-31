package agentserver

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/transcript"
)

var terminalControl = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

type action struct {
	Command  string `json:"command"`
	Path     string `json:"path"`
	Message  string `json:"message"`
	Name     string `json:"name"`
	TaskList []struct {
		Title  string `json:"title"`
		Status string `json:"status"`
	} `json:"task_list"`
}

// record keeps e in the Run's transcript and in its tally.
func (s *session) record(rec *transcript.Recorder, e event) {
	switch e.Kind {
	case kindMessage:
		if e.Source != sourceAgent {
			return
		}
		s.said(rec, e.LLMMessage.ReasoningContent, joined(e.LLMMessage.Content))
	case "ActionEvent":
		s.said(rec, e.ReasoningContent, joined(e.Thought))
		s.acted(rec, e)
	case "ObservationEvent":
		if e.ToolName == "finish" {
			return
		}
		status := "completed"
		if e.Observation.IsError {
			status = "failed"
		}
		s.answered(rec, e, status, joined(e.Observation.Content))
	case "AgentErrorEvent":
		s.answered(rec, e, "failed", stringOrJSON(e.Error))
	case "UserRejectObservation":
		s.answered(rec, e, "failed", e.RejectionReason)
	case "ConversationErrorEvent":
		s.failure = &e
	}
}

func (s *session) said(rec *transcript.Recorder, thought, message string) {
	if thought != "" {
		rec.Thought(thought)
	}
	if message != "" {
		rec.Message(message)
		s.lastMessage = message
	}
}

func (s *session) acted(rec *transcript.Recorder, e event) {
	var a action
	_ = json.Unmarshal(e.Action, &a)
	if e.ToolName == "finish" {
		s.said(rec, "", a.Message)
		return
	}
	kind := toolKind(e.ToolName, a)
	s.begun[e.ToolCallID] = e.at()
	s.toolCalls++
	s.toolsByKind[kind]++
	if e.ToolName == "task_tracker" && a.Command == "plan" {
		steps := make([]transcript.Step, 0, len(a.TaskList))
		for _, t := range a.TaskList {
			steps = append(steps, transcript.Step{Content: strings.TrimSpace(t.Title), Status: planStatus(t.Status)})
		}
		rec.Plan(steps)
	}
	title := e.Summary
	if title == "" {
		title = e.ToolName
	}
	ev := transcript.ToolEvent{ID: e.ToolCallID, Tool: e.ToolName, Title: title, Kind: kind, Status: "in_progress"}
	switch {
	case e.ToolName == "file_editor" && a.Path != "":
		ev.Input, ev.Paths = a.Path, []string{a.Path}
	case a.Command != "":
		ev.Input = a.Command
	case a.Name != "":
		ev.Input = a.Name
	default:
		ev.Input = string(e.Action)
	}
	rec.Tool(ev)
}

func (s *session) answered(rec *transcript.Recorder, e event, status, output string) {
	rec.Tool(transcript.ToolEvent{ID: e.ToolCallID, Tool: e.ToolName, Status: status, Took: s.took(e), ExitCode: e.Observation.ended()})
	rec.ToolOutput(e.ToolCallID, terminalControl.ReplaceAllString(output, ""))
}

// took is how long the call that e answers worked. The adapter reads the
// server's events in batches, so when it sees them says little about that.
func (s *session) took(e event) time.Duration {
	begun, ended := s.begun[e.ToolCallID], e.at()
	delete(s.begun, e.ToolCallID)
	if begun.IsZero() || ended.IsZero() {
		return 0
	}
	return ended.Sub(begun)
}

func toolKind(name string, a action) string {
	switch name {
	case "terminal":
		return "execute"
	case "file_editor":
		if a.Command == "view" {
			return "read"
		}
		return "edit"
	case "invoke_skill":
		return "read"
	case "task_tracker":
		return "think"
	}
	return "other"
}

func planStatus(s string) string {
	switch s {
	case "done":
		return "completed"
	case "in_progress":
		return "in_progress"
	}
	return "pending"
}

func stringOrJSON(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}
