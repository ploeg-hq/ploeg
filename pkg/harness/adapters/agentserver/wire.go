package agentserver

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// The statuses a conversation reports in its execution_status events.
const (
	statusRunning  = "running"
	statusFinished = "finished"
	statusPaused   = "paused"
	statusStuck    = "stuck"
	statusError    = "error"
	statusIdle     = "idle"
	statusWaiting  = "waiting_for_confirmation"
)

const (
	kindMessage = "MessageEvent"
	sourceAgent = "agent"
	sourceUser  = "user"
)

func atRest(status string) bool {
	switch status {
	case statusFinished, statusPaused, statusStuck, statusError, statusIdle, statusWaiting:
		return true
	}
	return false
}

type message struct {
	Role    string `json:"role"`
	Content []text `json:"content"`
	Run     bool   `json:"run"`
}

type text struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func userMessage(s string) message {
	return message{Role: "user", Content: []text{{Type: "text", Text: s}}, Run: true}
}

type startRequest struct {
	AgentSettings      agentSettings     `json:"agent_settings"`
	Workspace          workspace         `json:"workspace"`
	InitialMessage     message           `json:"initial_message"`
	MaxIterations      int               `json:"max_iterations"`
	ConfirmationPolicy map[string]string `json:"confirmation_policy"`
	HookConfig         struct{}          `json:"hook_config"`
	Autotitle          bool              `json:"autotitle"`
}

type workspace struct {
	WorkingDir string `json:"working_dir"`
}

type agentSettings struct {
	AgentKind    string               `json:"agent_kind"`
	LLM          llmSettings          `json:"llm"`
	Tools        []tool               `json:"tools"`
	AgentContext agentContext         `json:"agent_context"`
	MCPConfig    map[string]mcpServer `json:"mcp_config,omitempty"`
}

type llmSettings struct {
	Model               string            `json:"model"`
	BaseURL             string            `json:"base_url,omitempty"`
	APIKey              string            `json:"api_key,omitempty"`
	UsageID             string            `json:"usage_id"`
	Timeout             int               `json:"timeout"`
	MaxOutputTokens     int               `json:"max_output_tokens"`
	ExtraHeaders        map[string]string `json:"extra_headers,omitempty"`
	CapabilityOverrides map[string]bool   `json:"capability_overrides"`
}

type tool struct {
	Name   string            `json:"name"`
	Params map[string]string `json:"params,omitempty"`
}

type agentContext struct {
	LoadProjectSkills bool `json:"load_project_skills"`
	LoadUserSkills    bool `json:"load_user_skills"`
	LoadPublicSkills  bool `json:"load_public_skills"`
	LoadMemory        bool `json:"load_memory"`
}

type mcpServer struct {
	URL       string            `json:"url"`
	Transport string            `json:"transport"`
	Headers   map[string]string `json:"headers"`
}

func newStartRequest(repoDir, prompt string, llm harness.LLMEnv, sendReasoning bool) startRequest {
	settings := llmSettings{
		Model: "litellm_proxy/" + llm.Model, BaseURL: llm.BaseURL, APIKey: llm.APIKey, UsageID: "agent",
		Timeout: int(modelCallTimeout.Seconds()), MaxOutputTokens: maxOutputTokens,
		CapabilityOverrides: map[string]bool{"send_reasoning_content": sendReasoning},
	}
	if llm.TraceID != "" {
		settings.ExtraHeaders = map[string]string{"x-litellm-trace-id": llm.TraceID}
	}
	return startRequest{
		AgentSettings: agentSettings{
			AgentKind: "openhands",
			LLM:       settings,
			// A tmux server would leave the process group Ploeg ends with the Run.
			Tools:        []tool{{Name: "terminal", Params: map[string]string{"terminal_type": "subprocess"}}, {Name: "file_editor"}, {Name: "task_tracker"}},
			AgentContext: agentContext{LoadProjectSkills: true, LoadUserSkills: true},
			MCPConfig:    mcpServers(llm),
		},
		Workspace:          workspace{WorkingDir: repoDir},
		InitialMessage:     userMessage(prompt),
		MaxIterations:      maxIterations,
		ConfirmationPolicy: map[string]string{"kind": "NeverConfirm"},
	}
}

func mcpServers(llm harness.LLMEnv) map[string]mcpServer {
	if llm.APIKey == "" {
		return nil
	}
	out := map[string]mcpServer{}
	for _, s := range llm.MCPServers {
		out[s.Name] = mcpServer{URL: s.URL, Transport: "http", Headers: map[string]string{"Authorization": "Bearer " + llm.APIKey}}
	}
	if llm.MCPURL != "" {
		out["litellm"] = mcpServer{URL: llm.MCPURL, Transport: "http", Headers: map[string]string{"x-litellm-api-key": "Bearer " + llm.APIKey}}
	}
	return out
}

type conversation struct {
	ID     string `json:"id"`
	Status string `json:"execution_status"`
	Stats  struct {
		ByUsage map[string]metrics `json:"usage_to_metrics"`
	} `json:"stats"`
}

type metrics struct {
	CostUSD float64 `json:"accumulated_cost"`
	Tokens  struct {
		Prompt     int64 `json:"prompt_tokens"`
		Completion int64 `json:"completion_tokens"`
		CacheRead  int64 `json:"cache_read_tokens"`
	} `json:"accumulated_token_usage"`
}

// event is one entry of a conversation, with the fields of every kind Ploeg
// reads. Kinds it does not know are ignored.
type event struct {
	ID               string          `json:"id"`
	Kind             string          `json:"kind"`
	Source           string          `json:"source"`
	Key              string          `json:"key"`
	Value            json.RawMessage `json:"value"`
	Thought          []text          `json:"thought"`
	ReasoningContent string          `json:"reasoning_content"`
	Summary          string          `json:"summary"`
	ToolName         string          `json:"tool_name"`
	ToolCallID       string          `json:"tool_call_id"`
	Action           json.RawMessage `json:"action"`
	Observation      observation     `json:"observation"`
	Timestamp        string          `json:"timestamp"`
	LLMMessage       struct {
		Role             string `json:"role"`
		Content          []text `json:"content"`
		ReasoningContent string `json:"reasoning_content"`
	} `json:"llm_message"`
	Error           json.RawMessage `json:"error"`
	RejectionReason string          `json:"rejection_reason"`
	Code            string          `json:"code"`
	Detail          string          `json:"detail"`
}

// observation is what a tool returned. ExitCode is a command's.
type observation struct {
	Content  []text `json:"content"`
	IsError  bool   `json:"is_error"`
	ExitCode *int   `json:"exit_code"`
}

// stillRunning is the exit code the server gives a command it stopped waiting
// for.
const stillRunning = -1

func (o observation) ended() *int {
	if o.ExitCode == nil || *o.ExitCode == stillRunning {
		return nil
	}
	return o.ExitCode
}

// at is when the event happened by the server's clock, which writes local time
// without a zone, or zero when it does not say.
func (e event) at() time.Time {
	at, err := time.ParseInLocation("2006-01-02T15:04:05.999999999", e.Timestamp, time.Local)
	if err != nil {
		return time.Time{}
	}
	return at
}

// status is what an execution_status event says, "" for any other event.
func (e event) status() string {
	if e.Kind != "ConversationStateUpdateEvent" || e.Key != "execution_status" {
		return ""
	}
	var s string
	_ = json.Unmarshal(e.Value, &s)
	return s
}

func joined(parts []text) string {
	var out []string
	for _, p := range parts {
		if p.Text != "" {
			out = append(out, p.Text)
		}
	}
	return strings.Join(out, "\n")
}
