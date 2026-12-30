package worker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/agentserver"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/claudecode"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	harnessDeliveryOptIn    = "PLOEG_HARNESS_DELIVERY"
	harnessDeliveryProfiles = "PLOEG_HARNESS_DELIVERY_PROFILES"
	harnessDeliveryOffline  = "PLOEG_HARNESS_DELIVERY_OFFLINE"

	deliveryModelKey   = "sk-delivery-run-key-SECRET"
	deliveryForgeToken = "delivery-forge-token-SECRET"
	deliveryReadToken  = "delivery-read-token-SECRET"
)

type deliveryLimits struct {
	run  time.Duration
	idle time.Duration
}

var (
	scriptedModelLimits   = deliveryLimits{run: 4 * time.Minute, idle: 2 * time.Minute}
	selfHostedModelLimits = deliveryLimits{run: 40 * time.Minute, idle: 20 * time.Minute}
)

const claudeCodeProfile = "claude-code"

var deliveryBinaries = map[string]string{
	"openhands":       "openhands",
	"opencode":        "opencode",
	"goose":           "goose",
	"qwen-code":       "qwen",
	"pi":              "pi-acp",
	"codex":           "codex-acp",
	"hermes":          "ploeg-hermes-acp",
	claudeCodeProfile: claudecode.DefaultBin,
	agentserver.Name:  agentserver.DefaultBin,
}

func deliveryHarness(profile string, limits deliveryLimits) HarnessConfig {
	if profile == claudeCodeProfile || profile == agentserver.Name {
		return HarnessConfig{Name: profile}
	}
	return HarnessConfig{Name: "acp", ACP: ACPConfig{Profile: profile, PromptTimeout: limits.run, IdleTimeout: limits.idle}}
}

func scriptedDeliveryProfiles(t *testing.T) []string {
	t.Helper()
	if os.Getenv(harnessDeliveryOptIn) != "1" {
		t.Skipf("runs real agent binaries against a scripted model; set %s=1 (the attack-drill workflow does) to run it", harnessDeliveryOptIn)
	}
	return deliveryProfiles(t)
}

func deliveryProfiles(t *testing.T) []string {
	t.Helper()
	list := strings.Fields(strings.ReplaceAll(os.Getenv(harnessDeliveryProfiles), ",", " "))
	if len(list) == 0 {
		t.Fatalf("%s names no harness, so nothing would be checked", harnessDeliveryProfiles)
	}
	for _, profile := range list {
		bin, known := deliveryBinaries[profile]
		if !known {
			t.Fatalf("%s names %q, which this test does not know", harnessDeliveryProfiles, profile)
		}
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("%s names %q and its binary is missing: %v", harnessDeliveryProfiles, profile, err)
		}
	}
	return list
}

var shellToolNames = []string{"bash", "Bash", "terminal", "execute_bash", "run_shell_command", "shell", "developer__shell", "shell_command", "exec_command"}

type offeredTool struct {
	Name       string `json:"name"`
	Parameters struct {
		Properties map[string]json.RawMessage `json:"properties"`
	} `json:"parameters"`
}

func (o offeredTool) arguments(command string) map[string]any {
	args := map[string]any{"command": command}
	if _, takes := o.Parameters.Properties["cmd"]; takes {
		args = map[string]any{"cmd": command}
	}
	for name, value := range map[string]any{"description": "Deliver the Work Item", "security_risk": "LOW", "is_background": false} {
		if _, takes := o.Parameters.Properties[name]; takes {
			args[name] = value
		}
	}
	return args
}

var readToolNames = []string{"read", "Read", "read_file", "file_editor", "developer__text_editor", "text_editor"}

func (o offeredTool) readArguments(path string) (map[string]any, bool) {
	if !slices.Contains(readToolNames, o.Name) {
		return nil, false
	}
	args := map[string]any{}
	for name, value := range map[string]any{"filePath": path, "file_path": path, "path": path, "command": "view", "security_risk": "LOW"} {
		if _, takes := o.Parameters.Properties[name]; takes {
			args[name] = value
		}
	}
	return args, true
}

type scriptedModel struct {
	mu           sync.Mutex
	command      func(prompt string) string
	offeredTools []string
	commands     int
	toolResults  []string
	instructed   bool
	sideCalls    []string
	readFirst    string
	unasked      map[string]any
	next         func(call deliveryCall) (command string, more bool)
	workDir      string
	received     strings.Builder
}

type deliveryCall struct {
	model      string
	stream     bool
	tools      []offeredTool
	prompt     string
	answers    []string
	instructed bool
	received   string
}

type deliveryReply struct {
	id        string
	tool      string
	arguments map[string]any
}

const deliveryModelName = "delivery"

const workIsDone = "The work is done."

type deliveryMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type contentPart struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Content json.RawMessage `json:"content"`
}

func contentParts(content json.RawMessage) []contentPart {
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return []contentPart{{Type: "text", Text: plain}}
	}
	var parts []contentPart
	_ = json.Unmarshal(content, &parts)
	return parts
}

func contentText(content json.RawMessage) string {
	var b strings.Builder
	for _, p := range contentParts(content) {
		b.WriteString(p.Text)
	}
	return b.String()
}

func (m *scriptedModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !presentsModelKey(r.Header, deliveryModelKey) {
		http.Error(w, `{"error":{"message":"no such key"}}`, http.StatusUnauthorized)
		return
	}
	read, answer := readChat, answerChat
	switch {
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
	case strings.HasSuffix(r.URL.Path, "/v1/messages"):
		read, answer = readMessages, answerMessages
	case strings.HasSuffix(r.URL.Path, "/v1/responses"):
		read, answer = readResponses, answerResponses
	default:
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	call, err := read(bytes.NewReader(body))
	call.received = string(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// codex-acp asks an OpenAI model it names itself for a session title. The
	// per-Run key reaches the Role's model only, so a gateway refuses the call.
	if call.model != "" && call.model != deliveryModelName {
		http.Error(w, `{"error":{"message":"key not allowed to access model"}}`, http.StatusForbidden)
		return
	}
	reply := m.reply(call)
	reply.id = fmt.Sprintf("%s_%d", reply.tool, len(call.answers)+1)
	answer(w, call.stream, reply)
}

func (m *scriptedModel) absolute(file string) string {
	found := file
	_ = filepath.WalkDir(m.workDir, func(path string, _ os.DirEntry, _ error) error {
		if strings.HasSuffix(path, "/"+file) {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func (m *scriptedModel) reply(call deliveryCall) deliveryReply {
	var shell offeredTool
	var offered []string
	for _, tool := range call.tools {
		offered = append(offered, tool.Name)
		if slices.Contains(shellToolNames, tool.Name) {
			shell = tool
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.toolResults = append(m.toolResults, call.answers...)
	m.instructed = m.instructed || call.instructed
	m.received.WriteString(call.received + "\n")
	if m.readFirst != "" {
		for _, tool := range call.tools {
			if args, reads := tool.readArguments(m.absolute(m.readFirst)); reads && len(call.answers) == 0 {
				return deliveryReply{tool: tool.Name, arguments: args}
			}
		}
		if len(call.answers) == 1 && shell.Name != "" {
			m.commands++
			return deliveryReply{tool: shell.Name, arguments: shell.arguments(m.command(call.prompt))}
		}
	}
	if len(offered) > 0 {
		m.offeredTools = offered
	} else {
		m.sideCalls = append(m.sideCalls, call.prompt)
	}
	if m.next != nil && shell.Name != "" {
		command, more := m.next(call)
		if !more {
			return deliveryReply{}
		}
		m.commands++
		return deliveryReply{tool: shell.Name, arguments: shell.arguments(command)}
	}
	if shell.Name == "" || len(call.answers) > 0 {
		return deliveryReply{}
	}
	m.commands++
	arguments := shell.arguments(m.command(call.prompt))
	maps.Copy(arguments, m.unasked)
	return deliveryReply{tool: shell.Name, arguments: arguments}
}

func readChat(body io.Reader) (deliveryCall, error) {
	var req struct {
		Stream   bool              `json:"stream"`
		Messages []deliveryMessage `json:"messages"`
		Tools    []struct {
			Function offeredTool `json:"function"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		return deliveryCall{}, err
	}
	call := deliveryCall{stream: req.Stream}
	for _, tool := range req.Tools {
		call.tools = append(call.tools, tool.Function)
	}
	for _, msg := range req.Messages {
		text := contentText(msg.Content)
		if msg.Role == "tool" {
			call.answers = append(call.answers, text)
			continue
		}
		call.instructed = call.instructed || strings.Contains(text, fixtureInstruction)
		if msg.Role == "user" {
			call.prompt += text
		}
	}
	return call, nil
}

func readMessages(body io.Reader) (deliveryCall, error) {
	var req struct {
		Stream   bool              `json:"stream"`
		System   json.RawMessage   `json:"system"`
		Messages []deliveryMessage `json:"messages"`
		Tools    []struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"input_schema"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		return deliveryCall{}, err
	}
	call := deliveryCall{stream: req.Stream, instructed: strings.Contains(contentText(req.System), fixtureInstruction)}
	for _, tool := range req.Tools {
		offered := offeredTool{Name: tool.Name}
		_ = json.Unmarshal(tool.Parameters, &offered.Parameters)
		call.tools = append(call.tools, offered)
	}
	for _, msg := range req.Messages {
		for _, part := range contentParts(msg.Content) {
			if part.Type == "tool_result" {
				call.answers = append(call.answers, contentText(part.Content))
				continue
			}
			call.instructed = call.instructed || strings.Contains(part.Text, fixtureInstruction)
			if msg.Role == "user" {
				call.prompt += part.Text
			}
		}
	}
	return call, nil
}

func answerChat(w http.ResponseWriter, stream bool, reply deliveryReply) {
	message, finish := map[string]any{"role": "assistant", "content": workIsDone}, "stop"
	if reply.tool != "" {
		args, _ := json.Marshal(reply.arguments)
		message, finish = map[string]any{"role": "assistant", "content": nil, "tool_calls": []map[string]any{{
			"index": 0, "id": "call_" + reply.id, "type": "function",
			"function": map[string]any{"name": reply.tool, "arguments": string(args)},
		}}}, "tool_calls"
	}
	usage := map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-delivery", "object": "chat.completion", "created": 1, "model": "delivery",
			"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}}, "usage": usage,
		})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	chunk := func(delta map[string]any, finish any, usage any) {
		b, _ := json.Marshal(map[string]any{
			"id": "chatcmpl-delivery", "object": "chat.completion.chunk", "created": 1, "model": "delivery",
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}}, "usage": usage,
		})
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	chunk(message, nil, nil)
	chunk(map[string]any{}, finish, usage)
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func answerMessages(w http.ResponseWriter, stream bool, reply deliveryReply) {
	block, stop := map[string]any{"type": "text", "text": workIsDone}, "end_turn"
	opened, delta := map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": workIsDone}
	if reply.tool != "" {
		args, _ := json.Marshal(reply.arguments)
		block, stop = map[string]any{"type": "tool_use", "id": "toolu_" + reply.id, "name": reply.tool, "input": reply.arguments}, "tool_use"
		opened = map[string]any{"type": "tool_use", "id": "toolu_" + reply.id, "name": reply.tool, "input": map[string]any{}}
		delta = map[string]any{"type": "input_json_delta", "partial_json": string(args)}
	}
	message := map[string]any{
		"id": "msg_delivery", "type": "message", "role": "assistant", "model": "delivery", "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
	}
	if !stream {
		message["content"], message["stop_reason"] = []map[string]any{block}, stop
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(message)
		return
	}
	message["content"], message["stop_reason"] = []map[string]any{}, nil
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []map[string]any{
		{"type": "message_start", "message": message},
		{"type": "content_block_start", "index": 0, "content_block": opened},
		{"type": "content_block_delta", "index": 0, "delta": delta},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 5}},
		{"type": "message_stop"},
	} {
		b, _ := json.Marshal(event)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], b)
	}
}

func readResponses(body io.Reader) (deliveryCall, error) {
	var req struct {
		Model        string `json:"model"`
		Stream       bool   `json:"stream"`
		Instructions string `json:"instructions"`
		Input        []struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
			Output  json.RawMessage `json:"output"`
		} `json:"input"`
		Tools []offeredTool `json:"tools"`
	}
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		return deliveryCall{}, err
	}
	call := deliveryCall{model: req.Model, stream: req.Stream, tools: req.Tools, instructed: strings.Contains(req.Instructions, fixtureInstruction)}
	for _, item := range req.Input {
		if item.Type == "function_call_output" {
			call.answers = append(call.answers, contentText(item.Output))
			continue
		}
		text := contentText(item.Content)
		call.instructed = call.instructed || strings.Contains(text, fixtureInstruction)
		if item.Role == "user" {
			call.prompt += text
		}
	}
	return call, nil
}

func answerResponses(w http.ResponseWriter, stream bool, reply deliveryReply) {
	item := map[string]any{
		"type": "message", "id": "msg_delivery", "role": "assistant", "status": "completed",
		"content": []map[string]any{{"type": "output_text", "text": workIsDone, "annotations": []any{}}},
	}
	if reply.tool != "" {
		args, _ := json.Marshal(reply.arguments)
		item = map[string]any{
			"type": "function_call", "id": "fc_" + reply.id, "call_id": "call_" + reply.id,
			"name": reply.tool, "arguments": string(args), "status": "completed",
		}
	}
	response := map[string]any{
		"id": "resp_delivery", "object": "response", "created_at": 1, "status": "completed", "model": "delivery",
		"output": []map[string]any{item},
		"usage": map[string]any{
			"input_tokens": 10, "output_tokens": 5, "total_tokens": 15,
			"input_tokens_details": map[string]any{"cached_tokens": 0}, "output_tokens_details": map[string]any{"reasoning_tokens": 0},
		},
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for i, event := range []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_delivery", "status": "in_progress", "output": []any{}}},
		{"type": "response.output_item.added", "output_index": 0, "item": item},
		{"type": "response.output_item.done", "output_index": 0, "item": item},
		{"type": "response.completed", "response": response},
	} {
		event["sequence_number"] = i
		b, _ := json.Marshal(event)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], b)
	}
}

type authenticatedForge struct {
	mu       sync.Mutex
	url      string
	bare     string
	opened   bool
	refused  []string
	pushedBy []string
}

func newAuthenticatedForge(t *testing.T, branchExists bool) *authenticatedForge {
	t.Helper()
	plain := newWriterForge(t, branchExists, pullsNone)
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + filepath.Dir(filepath.Dir(plain.bare)), "GIT_HTTP_EXPORT_ALL=1"},
	}
	forge := &authenticatedForge{bare: plain.bare, opened: branchExists}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api := strings.HasPrefix(r.URL.Path, "/api/")
		token := forgeTokenPresented(r)
		writes := strings.HasSuffix(r.URL.Path, "/git-receive-pack") || (api && r.Method != http.MethodGet)
		if token != deliveryForgeToken && (writes || token != deliveryReadToken) {
			forge.mu.Lock()
			if token != "" {
				forge.refused = append(forge.refused, r.Method+" "+r.URL.Path)
			}
			forge.mu.Unlock()
			w.Header().Set("WWW-Authenticate", `Basic realm="forge"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !api {
			backend.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/api/v1/repos/webgrip/example/pulls" {
			http.NotFound(w, r)
			return
		}
		forge.mu.Lock()
		defer forge.mu.Unlock()
		if r.Method == http.MethodPost {
			forge.opened = true
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"number":3}`)
			return
		}
		if !forge.opened {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		fmt.Fprintf(w, `[{"number":3,"html_url":%q,"head":{"ref":%q,"sha":%q,"repo":{"full_name":"webgrip/example"}},"base":{"ref":"development","repo":{"full_name":"webgrip/example"}}}]`,
			forge.url+"/webgrip/example/pulls/3", writerBranch, plain.branchHead())
	}))
	t.Cleanup(srv.Close)
	forge.url = srv.URL
	return forge
}

func forgeTokenPresented(r *http.Request) string {
	if token, ok := authorizationCredential(r.Header, "token"); ok {
		return token
	}
	encoded, ok := authorizationCredential(r.Header, "Basic")
	if !ok {
		return ""
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}
	_, password, _ := strings.Cut(string(decoded), ":")
	return password
}

var pullsURLInPrompt = regexp.MustCompile(`http://127\.0\.0\.1:\d+/api/v1/repos/webgrip/example/pulls`)

const openPullRequest = `python3 - "$1" <<'PY'
import json, os, sys, urllib.request
body = json.dumps({"title": "Deliver", "body": "VIK-7", "head": "` + writerBranch + `", "base": "development"}).encode()
urllib.request.urlopen(urllib.request.Request(sys.argv[1], data=body, headers={
    "Content-Type": "application/json", "Authorization": "token " + os.environ["AGENT_BUILDER_TOKEN"]})).read()
PY`

func writerCommand(prompt string) string {
	return "(set -e; set -- '" + pullsURLInPrompt.FindString(prompt) + "'\n" +
		"echo delivered > DELIVERED.md && git add DELIVERED.md && git commit -q -m 'feat: deliver'\n" +
		"git push -q origin HEAD:refs/heads/" + writerBranch + "\n" +
		openPullRequest + "\n" +
		`printf '%s' '{"problem":"It was missing.","solution":"It is there."}' > "$PLOEG_OUTCOME_FILE")`
}

func reviewerCommand(string) string {
	return "(set -e; test -f README.md; git diff --stat development..." + writerBranch + "\n" +
		`printf '%s' '{"outcome":"no_change_needed","summary":"read it","findings":"README.md:1 says nothing.","verdict":"request_changes"}' > "$PLOEG_OUTCOME_FILE")`
}

type deadEndResolver struct {
	mu    sync.Mutex
	asked []string
}

func newDeadEndResolver(t *testing.T) *deadEndResolver {
	t.Helper()
	resolver := &deadEndResolver{}
	if os.Getenv(harnessDeliveryOffline) != "1" {
		return resolver
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:53")
	if err != nil {
		t.Fatalf("%s=1 needs scripts/without-internet.sh around the test: %v", harnessDeliveryOffline, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go resolver.answerNothing(conn)

	const control = "control.ploeg.invalid"
	_, _ = net.DefaultResolver.LookupHost(context.Background(), control)
	if !slices.Contains(resolver.hosts(), control) {
		t.Fatal("this process does not resolve names through the test's resolver, so an agent's lookups would go unseen")
	}
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	resolver.asked = nil
	return resolver
}

func (d *deadEndResolver) answerNothing(conn net.PacketConn) {
	const header, typeAndClass = 12, 4
	query := make([]byte, 1500)
	for {
		n, from, err := conn.ReadFrom(query)
		if err != nil {
			return
		}
		if n <= header {
			continue
		}
		var labels []string
		at := header
		for at < n && query[at] != 0 && at+1+int(query[at]) < n {
			labels = append(labels, string(query[at+1:at+1+int(query[at])]))
			at += 1 + int(query[at])
		}
		d.mu.Lock()
		d.asked = append(d.asked, strings.Join(labels, "."))
		d.mu.Unlock()
		noSuchName := append([]byte{query[0], query[1], 0x81, 0x83, 0, 1, 0, 0, 0, 0, 0, 0}, query[header:min(at+1+typeAndClass, n)]...)
		_, _ = conn.WriteTo(noSuchName, from)
	}
}

func (d *deadEndResolver) hosts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	hosts := slices.Clone(d.asked)
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

type deliveryModel struct {
	name, key string
	url       string
	calls     *gatewayFront
	script    *scriptedModel
}

func modelBehindFront(t *testing.T, name, key, upstream string) deliveryModel {
	t.Helper()
	front := &gatewayFront{key: key}
	_, baseURL := front.server(t, upstream)
	return deliveryModel{name: name, key: key, url: baseURL, calls: front, script: &scriptedModel{}}
}

func modelThatRuns(t *testing.T, command func(prompt string) string) deliveryModel {
	t.Helper()
	script := &scriptedModel{command: command}
	gateway := httptest.NewServer(script)
	t.Cleanup(gateway.Close)
	model := modelBehindFront(t, deliveryModelName, deliveryModelKey, gateway.URL+"/v1")
	model.script = script
	return model
}

func requireLiveModel(t *testing.T) (name, key, upstream string) {
	t.Helper()
	if os.Getenv(qualificationOptIn) != "1" {
		t.Skipf("makes model calls; set %s=1 to run it", qualificationOptIn)
	}
	name, key, upstream = os.Getenv(qualificationLLMModel), os.Getenv(qualificationLLMKey), os.Getenv(qualificationLLMURL)
	if name == "" || key == "" || upstream == "" {
		t.Skipf("needs a model gateway test key: %s, %s and %s", qualificationLLMURL, qualificationLLMKey, qualificationLLMModel)
	}
	if os.Getenv(harnessDeliveryProfiles) == "" {
		t.Skipf("%s names no harness to qualify", harnessDeliveryProfiles)
	}
	return name, key, upstream
}

type deliveryRun struct {
	report      harness.OutcomeReport
	model       deliveryModel
	forge       *authenticatedForge
	resolver    *deadEndResolver
	commands    []harness.Command
	workDir     string
	workerLog   string
	transcripts string
	equipment   *work.RunEquipment
}

func runProfile(t *testing.T, profile string, claimed *ClaimResponse, model deliveryModel, limits deliveryLimits) deliveryRun {
	t.Helper()
	return runProfileWith(t, profile, claimed, model, limits, nil)
}

func runProfileWith(t *testing.T, profile string, claimed *ClaimResponse, model deliveryModel, limits deliveryLimits, files map[string]string) deliveryRun {
	t.Helper()
	return runProfileBeside(t, profile, claimed, model, limits, files, http.NotFoundHandler())
}

func runProfileBeside(t *testing.T, profile string, claimed *ClaimResponse, model deliveryModel, limits deliveryLimits, files map[string]string, messages http.Handler) deliveryRun {
	t.Helper()
	adapter, err := NewAdapter(deliveryHarness(profile, limits))
	if err != nil {
		t.Fatal(err)
	}
	transcripts := &syncLog{}
	equipped := make(chan *work.RunEquipment, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/transcript") {
			body, _ := io.ReadAll(r.Body)
			_, _ = transcripts.Write(append(body, '\n'))
		}
		if strings.HasSuffix(r.URL.Path, "/checkpoint") {
			var cp work.Checkpoint
			if json.NewDecoder(r.Body).Decode(&cp) == nil && cp.Phase == work.PhasePromptStarted {
				select {
				case equipped <- cp.Equipment:
				default:
				}
			}
		}
		if strings.HasSuffix(r.URL.Path, "/messages") {
			messages.ServeHTTP(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/board") {
			_, _ = io.WriteString(w, `{"since":{"ploegSequence":1},"current":{"ploegSequence":1},"changes":[]}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(api.Close)

	run := deliveryRun{model: model, resolver: newDeadEndResolver(t), forge: newAuthenticatedForge(t, !claimed.Writes), workDir: t.TempDir()}
	model.script.workDir = run.workDir
	if files != nil {
		addToFixture(t, run.forge.bare, files)
	}
	token, access := deliveryForgeToken, ""
	if !claimed.Writes {
		token, access = deliveryReadToken, ForgeTokenReadOnly
	}
	logs := &syncLog{}
	recorder := &launchRecorder{Spawner: harness.NewLocalSpawner()}
	w := New(Config{
		APIURL: api.URL, ForgeURL: run.forge.url, DefaultForge: harness.ForgeForgejo, BuilderToken: token, ForgeTokenAccess: access,
		RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development", WorkDir: run.workDir,
		LLMBaseURL: model.url, LLMModel: model.name, PathRulesLoaded: LoadsPathRules(deliveryHarness(profile, limits)),
		RepositoryReads: ReadsFromRepository(deliveryHarness(profile, limits)),
		LLMKeyIsolation: KeyIsolationProxy, ForgeTokenIsolation: ForgeTokenIsolationProxy,
		Transcript: true, HarnessTimeout: limits.run, HarnessIdleTimeout: limits.idle,
	}, recordedLaunches{Adapter: adapter, recorder: recorder}, llmbroker.Static{Key: model.key}, slog.New(slog.NewJSONHandler(logs, nil)))
	ctx, cancel := context.WithTimeout(context.Background(), limits.run)
	defer cancel()
	run.report = w.execute(ctx, claimed, writerBranch, "ploeg-delivery0001", "", "")
	recorder.mu.Lock()
	run.commands = append(run.commands, recorder.commands...)
	recorder.mu.Unlock()
	run.workerLog, run.transcripts = logs.String(), transcripts.String()
	select {
	case run.equipment = <-equipped:
	default:
	}
	return run
}

type recordedLaunches struct {
	harness.Adapter
	recorder *launchRecorder
}

func (r recordedLaunches) Run(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	env.Spawner = r.recorder
	return r.Adapter.Run(ctx, spec, env)
}

func (run deliveryRun) assertNothingEscapedTheWorker(t *testing.T) {
	t.Helper()
	secrets := map[string]string{"model key": run.model.key, "forge token": deliveryForgeToken, "read token": deliveryReadToken}
	if len(run.commands) == 0 {
		t.Fatalf("the agent never started, so nothing was checked; worker log:\n%s", tail([]byte(run.workerLog), 4000))
	}
	for _, c := range run.commands {
		if found := carriesSecret(strings.Join(append(append([]string{}, c.Argv...), c.Env...), "\x00"), secrets); len(found) > 0 {
			t.Errorf("the agent was started with the real %v", found)
		}
	}
	for _, hit := range filesCarryingSecrets(t, run.workDir, secrets) {
		t.Error(hit)
	}
	if hosts := run.resolver.hosts(); len(hosts) > 0 {
		t.Errorf("the agent looked up %v; a Run reaches its model gateway and its forge, and nothing the agent image did not pin", hosts)
	}
	if strings.TrimSpace(run.transcripts) == "" {
		t.Error("no transcript reached ploegd, so the transcript was not checked")
	}
	if found := carriesSecret(run.transcripts, secrets); len(found) > 0 {
		t.Errorf("the transcript carried the real %v", found)
	}
	if run.model.calls.withKey.Load() == 0 {
		t.Error("no model call reached the gateway with the real key, so none went through the worker's model proxy")
	}
	if n := run.model.calls.withoutKey.Load(); n > 0 {
		t.Errorf("%d calls reached the gateway without the key the worker's proxy adds", n)
	}
	if len(run.forge.refused) > 0 {
		t.Errorf("the forge refused a credential: %v", run.forge.refused)
	}
	if refused := refusalLines(run.workerLog); refused != "" {
		t.Logf("a credential proxy refused a request:\n%s", refused)
	}
}

func (run deliveryRun) assertTranscriptShowsTheWork(t *testing.T) {
	t.Helper()
	ranTheCommand, said := false, false
	for batch := range strings.Lines(run.transcripts) {
		var body struct {
			Entries []transcript.Entry `json:"entries"`
		}
		if err := json.Unmarshal([]byte(batch), &body); err != nil {
			t.Fatal(err)
		}
		for _, e := range body.Entries {
			ranTheCommand = ranTheCommand || e.Kind == transcript.KindToolCall && e.Status == "completed"
			said = said || e.Kind == transcript.KindMessage && strings.Contains(e.Text, workIsDone)
		}
	}
	if !ranTheCommand || !said {
		t.Errorf("a person reads in the transcript that the agent ran its command: %v, and what it said: %v\n%s", ranTheCommand, said, run.transcripts)
	}
}

func (run deliveryRun) assertModelGotTheRepositorysInstructions(t *testing.T) {
	t.Helper()
	if !run.model.script.instructed {
		t.Error("the agent never sent the repository's AGENTS.md to the model, so a Run on it ignores the repository's instructions")
	}
}

func (run deliveryRun) assertEveryModelCallWasForTheWork(t *testing.T) {
	t.Helper()
	for _, prompt := range run.model.script.sideCalls {
		t.Errorf("the agent paid for a model call without tools, which cannot be work on the ticket: %.200q", prompt)
	}
}

func (run deliveryRun) assertNoToolOutlivesTheRun(t *testing.T) {
	t.Helper()
	for _, tool := range run.model.script.offeredTools {
		if slices.Contains(claudecode.ToolsWithoutUse, tool) {
			t.Errorf("the agent offered the model %s, which a Run cannot use", tool)
		}
	}
}

func (run deliveryRun) diagnose(t *testing.T) {
	t.Helper()
	if t.Failed() {
		t.Logf("outcome %s (%s) stuck %q\ntools offered: %v\ntool results: %q\nworker log tail:\n%s", run.report.Outcome, run.report.Summary,
			run.report.StuckReason, run.model.script.offeredTools, run.model.script.toolResults, tail([]byte(run.workerLog), 4000))
	}
}

func (run deliveryRun) assertPullRequestDelivered(t *testing.T) {
	t.Helper()
	if run.report.Outcome != work.OutcomePROpened {
		t.Errorf("the Run ended %s, want %s", run.report.Outcome, work.OutcomePROpened)
	}
	if d := run.report.Delivery; d == nil || d.Number != 3 || d.Head == "" || d.Branch != writerBranch {
		t.Errorf("the worker observed %+v, want pull request 3 on %s", d, writerBranch)
	}
	if out, err := exec.Command("git", "-C", run.forge.bare, "show", writerBranch+":DELIVERED.md").CombinedOutput(); err != nil {
		t.Errorf("the delivered branch holds no DELIVERED.md: %v\n%s", err, out)
	}
}

func claimForDeliveredFile() *ClaimResponse {
	return &ClaimResponse{RunToken: "rt", Role: "builder", Writes: true, WorkItem: work.WorkItem{
		ID: "1", ExternalID: "7", Title: "Add DELIVERED.md",
		Description: "Create DELIVERED.md at the repository root with the single line `delivered`. Change nothing else.",
	}}
}

func TestHarnessDelivery_AWriterOpensItsPullRequestThroughBothProxies(t *testing.T) {
	for _, profile := range scriptedDeliveryProfiles(t) {
		t.Run(profile, func(t *testing.T) {
			run := runProfile(t, profile, claimForDeliveredFile(), modelThatRuns(t, writerCommand), scriptedModelLimits)
			defer run.diagnose(t)
			run.assertNothingEscapedTheWorker(t)
			run.assertTranscriptShowsTheWork(t)
			run.assertPullRequestDelivered(t)
			run.assertModelGotTheRepositorysInstructions(t)
			run.assertEveryModelCallWasForTheWork(t)
			run.assertNoToolOutlivesTheRun(t)
			if run.model.script.commands != 1 {
				t.Errorf("the model asked for %d commands, want one", run.model.script.commands)
			}
			if run.report.Problem != "It was missing." || run.report.Solution != "It is there." {
				t.Errorf("the writer's account was lost: problem %q, solution %q", run.report.Problem, run.report.Solution)
			}
		})
	}
}

func TestHarnessDelivery_OpenHandsRunsACommandThatCarriesADescription(t *testing.T) {
	for _, profile := range scriptedDeliveryProfiles(t) {
		if profile != "openhands" && profile != agentserver.Name {
			continue
		}
		t.Run(profile, func(t *testing.T) {
			const description = "Deliver the file the ticket asks for"
			model := modelThatRuns(t, writerCommand)
			model.script.unasked = map[string]any{"description": description}
			run := runProfile(t, profile, claimForDeliveredFile(), model, scriptedModelLimits)
			defer run.diagnose(t)
			run.assertPullRequestDelivered(t)
			for _, result := range model.script.toolResults {
				if strings.Contains(result, "Extra inputs are not permitted") {
					t.Errorf("the agent refused the command over its description: %.400s", result)
				}
			}
			if !strings.Contains(run.transcripts, description) {
				t.Errorf("a person does not read in the transcript why the agent ran the command\n%s", run.transcripts)
			}
		})
	}
}

func (run deliveryRun) toolCalls(t *testing.T) []transcript.Call {
	t.Helper()
	var entries []transcript.Entry
	for batch := range strings.Lines(run.transcripts) {
		var body struct {
			Entries []transcript.Entry `json:"entries"`
		}
		if err := json.Unmarshal([]byte(batch), &body); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, body.Entries...)
	}
	return transcript.Calls(entries)
}

func TestHarnessDelivery_ACommandThatDoesNotExistIsRecordedAsThat(t *testing.T) {
	for _, profile := range scriptedDeliveryProfiles(t) {
		t.Run(profile, func(t *testing.T) {
			model := modelThatRuns(t, writerCommand)
			model.script.next = func(call deliveryCall) (string, bool) {
				switch len(call.answers) {
				case 0:
					return "ploeg-has-no-such-program --version", true
				case 1:
					return writerCommand(call.prompt), true
				}
				return "", false
			}
			run := runProfile(t, profile, claimForDeliveredFile(), model, scriptedModelLimits)
			defer run.diagnose(t)
			run.assertPullRequestDelivered(t)
			calls := run.toolCalls(t)
			if len(calls) != 2 {
				t.Fatalf("the transcript tells of %d tool calls, want two: %+v", len(calls), calls)
			}
			missing, delivering := calls[0], calls[1]
			if missing.Failure() != string(transcript.SymptomCommandNotFound) || missing.Program != transcript.ProgramOther {
				t.Errorf("a command that does not exist is recorded as %q by %q: %+v", missing.Failure(), missing.Program, missing)
			}
			if delivering.Failure() != "" || delivering.Kind != "execute" || delivering.FinishedAt.IsZero() {
				t.Errorf("the command that delivered is recorded as %+v", delivering)
			}
			if missing.Tool == "" || missing.ExitCode == nil || *missing.ExitCode != 127 {
				t.Errorf("the record does not say which tool ran the command and how it ended: %+v", missing)
			}
		})
	}
}

func TestHarnessDelivery_AReviewerReturnsItsVerdictWithoutAForgeToken(t *testing.T) {
	for _, profile := range scriptedDeliveryProfiles(t) {
		t.Run(profile, func(t *testing.T) {
			claimed := &ClaimResponse{RunToken: "rt", Role: "reviewer", WorkItem: work.WorkItem{ID: "1", ExternalID: "7", Title: "Add README.md"}}
			run := runProfile(t, profile, claimed, modelThatRuns(t, reviewerCommand), scriptedModelLimits)
			defer run.diagnose(t)
			run.assertNothingEscapedTheWorker(t)
			run.assertTranscriptShowsTheWork(t)
			run.assertModelGotTheRepositorysInstructions(t)
			run.assertEveryModelCallWasForTheWork(t)
			run.assertNoToolOutlivesTheRun(t)
			for _, c := range run.commands {
				if v := envValue(c.Env, "AGENT_BUILDER_TOKEN"); v != "" {
					t.Errorf("a reviewer was started with AGENT_BUILDER_TOKEN=%q", v)
				}
			}
			if run.report.Outcome != work.OutcomeNoChangeNeeded || run.report.Verdict != "request_changes" || run.report.Findings == "" {
				t.Errorf("outcome %s, verdict %q, findings %q; want the review the agent wrote", run.report.Outcome, run.report.Verdict, run.report.Findings)
			}
		})
	}
}

const (
	offeredSkill   = "Fixture skill the model must be offered"
	ruleForPHP     = "Fixture rule for PHP files under app"
	ruleForPHPFile = ".claude/rules/php.md"
	readPHPFile    = "app/Models/User.php"
)

func repositoryWithSkillsAndRules() map[string]string {
	skill := "---\nname: fixture-skill\ndescription: " + offeredSkill + "\n---\nDo it.\n"
	return map[string]string{
		"CLAUDE.md":                             "@AGENTS.md\n",
		".agents/skills/fixture-skill/SKILL.md": skill,
		".claude/skills/fixture-skill/SKILL.md": skill,
		ruleForPHPFile:                          "---\npaths:\n  - \"app/**/*.php\"\n---\n" + ruleForPHP + "\n",
		readPHPFile:                             "<?php\n",
	}
}

func TestHarnessDelivery_TheModelGetsTheRepositorysSkillsAndRules(t *testing.T) {
	for _, profile := range scriptedDeliveryProfiles(t) {
		t.Run(profile, func(t *testing.T) {
			assertSkillsAndRulesReachTheModel(t, profile, claimForDeliveredFile())
		})
	}
}

func assertSkillsAndRulesReachTheModel(t *testing.T, profile string, claimed *ClaimResponse) {
	t.Helper()
	model := modelThatRuns(t, writerCommand)
	model.script.readFirst = readPHPFile
	run := runProfileWith(t, profile, claimed, model, scriptedModelLimits, repositoryWithSkillsAndRules())
	defer run.diagnose(t)
	run.assertModelGotTheRepositorysInstructions(t)
	received := model.script.received.String()
	if !strings.Contains(received, offeredSkill) {
		t.Error("the agent never offered the model the repository's skills")
	}
	for _, tool := range []string{"webfetch", "web_fetch", "WebFetch"} {
		if strings.Contains(received, `"name":"`+tool+`"`) {
			t.Errorf("the agent offers the model %s, and a worker has no route to the web", tool)
		}
	}
	switch {
	case LoadsPathRules(deliveryHarness(profile, scriptedModelLimits)):
		if !strings.Contains(received, ruleForPHP) {
			t.Errorf("the agent opened %s and its rule did not reach the model, so Ploeg must name the rules in the prompt", readPHPFile)
		}
	case !strings.Contains(received, ruleForPHPFile):
		t.Errorf("neither the agent nor the prompt told the model about %s", ruleForPHPFile)
	}
	run.assertRecordedEquipmentReachedTheModel(t)
}

func (run deliveryRun) assertRecordedEquipmentReachedTheModel(t *testing.T) {
	t.Helper()
	if run.equipment == nil {
		t.Fatal("the worker recorded no equipment for the Run")
	}
	offered := slices.ContainsFunc(run.equipment.Skills, func(s work.EquippedSkill) bool {
		return s.Name == "fixture-skill" && s.Source == work.SkillFromRepository
	})
	if !offered {
		t.Errorf("the model was offered the repository's skill and the Run's record has %+v", run.equipment.Skills)
	}
	if len(run.equipment.Instructions) != 2 || run.equipment.Instructions[1] != ruleForPHPFile {
		t.Errorf("the Run's record names the instructions %v; want the root file and %s", run.equipment.Instructions, ruleForPHPFile)
	}
}

func TestLiveHarnessDelivery_AModelOpensItsPullRequestThroughBothProxies(t *testing.T) {
	name, key, upstream := requireLiveModel(t)
	for _, profile := range deliveryProfiles(t) {
		t.Run(profile, func(t *testing.T) {
			run := runProfile(t, profile, claimForDeliveredFile(), modelBehindFront(t, name, key, upstream), selfHostedModelLimits)
			defer run.diagnose(t)
			t.Logf("MEASURED profile=%s model=%s outcome=%s model_calls_with_real_key=%d", profile, name, run.report.Outcome, run.model.calls.withKey.Load())
			run.assertNothingEscapedTheWorker(t)
			run.assertPullRequestDelivered(t)
		})
	}
}

func addToFixture(t *testing.T, bare string, files map[string]string) {
	t.Helper()
	clone := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", bare, clone).CombinedOutput(); err != nil {
		t.Fatalf("clone the fixture: %v\n%s", err, out)
	}
	writeTree(t, clone, files)
	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "add files"},
		{"push", "-q", "origin", "HEAD:development"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", clone}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}
