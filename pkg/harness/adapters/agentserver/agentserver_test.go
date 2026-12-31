package agentserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	fakeScenario = "PLOEG_FAKE_AGENT_SERVER"
	fakeRequests = "PLOEG_FAKE_AGENT_SERVER_REQUESTS"
)

// TestMain lets this test binary stand in for the agent-server program.
func TestMain(m *testing.M) {
	if scenario := os.Getenv(fakeScenario); scenario != "" {
		serveFake(scenario)
		return
	}
	os.Exit(m.Run())
}

type fakeServer struct {
	mu       sync.Mutex
	scenario string
	status   string
	events   []map[string]any
	turns    int
}

func (f *fakeServer) add(kind string, fields map[string]any) {
	e := map[string]any{"id": fmt.Sprintf("e%d", len(f.events)), "kind": kind}
	for k, v := range fields {
		e[k] = v
	}
	f.events = append(f.events, e)
}

func (f *fakeServer) state(status string) {
	f.status = status
	f.add("ConversationStateUpdateEvent", map[string]any{"key": "execution_status", "value": status})
}

func (f *fakeServer) turn() {
	f.turns++
	if f.scenario == "no-status-events" {
		f.status = statusFinished
		return
	}
	f.state(statusRunning)
	switch f.scenario {
	case "works", "report-on-request":
		f.add("ActionEvent", map[string]any{
			"reasoning_content": "I should look first", "thought": []any{map[string]any{"type": "text", "text": "Looking"}},
			"tool_name": "terminal", "tool_call_id": "c1", "summary": "List files", "action": map[string]any{"command": "ls"},
			"timestamp": "2026-12-30T12:00:00.250000",
		})
		f.add("ObservationEvent", map[string]any{
			"tool_name": "terminal", "tool_call_id": "c1", "timestamp": "2026-12-30T12:00:04.750000",
			"observation": map[string]any{"exit_code": 2, "content": []any{map[string]any{"type": "text", "text": "\x1b[?2004lREADME.md"}}},
		})
		for range 2 * eventsPerPage {
			f.add("ConversationStateUpdateEvent", map[string]any{"key": "stats", "value": map[string]any{}})
		}
		f.add("ActionEvent", map[string]any{"tool_name": "finish", "tool_call_id": "c2", "action": map[string]any{"message": "all done"}})
		if f.scenario == "report-on-request" && f.turns == 2 {
			_ = os.WriteFile(os.Getenv(harness.DropBoxEnv), []byte(`{"outcome":"approved","summary":"fine"}`), 0o600)
		}
		f.state(statusFinished)
	case "error":
		f.add("ConversationErrorEvent", map[string]any{"code": "LLMAuthenticationError", "detail": "401 from the gateway"})
		f.state(statusError)
	case "out-of-turns":
		f.add("ConversationErrorEvent", map[string]any{"code": codeMaxIterations, "detail": "500"})
		f.state(statusError)
	case "stuck":
		f.state(statusStuck)
	case "keeps-reading":
		f.add("ActionEvent", map[string]any{
			"thought":   []any{map[string]any{"type": "text", "text": "I cannot find the signature of Parse."}},
			"tool_name": "terminal", "tool_call_id": "c1", "action": map[string]any{"command": "grep -r Parse ."},
		})
	case "refuses-messages":
		time.AfterFunc(100*time.Millisecond, func() { f.mu.Lock(); defer f.mu.Unlock(); f.state(statusFinished) })
	case "crash":
		time.AfterFunc(50*time.Millisecond, func() { os.Exit(3) })
	}
}

// interjected answers a message sent while the agent works the way the SDK
// (1.73.1) saves one: between two steps, and by going on without another
// running event when the step it waited for finished the work.
func (f *fakeServer) interjected(body json.RawMessage) bool {
	var said message
	_ = json.Unmarshal(body, &said)
	saved := map[string]any{"source": sourceUser, "llm_message": map[string]any{"role": "user", "content": said.Content}}
	acts := func() {
		f.add("ActionEvent", map[string]any{"source": sourceAgent, "tool_name": "terminal", "tool_call_id": "c9", "action": map[string]any{"command": "ls"}})
	}
	later := func(do func()) {
		time.AfterFunc(60*time.Millisecond, func() { f.mu.Lock(); defer f.mu.Unlock(); do() })
	}
	switch f.scenario {
	case "hears":
		later(func() {
			f.add(kindMessage, saved)
			acts()
			if f.turns++; f.turns == 3 {
				f.state(statusFinished)
			}
		})
	case "finishes-first":
		f.state(statusFinished)
		later(func() {
			f.state(statusIdle)
			f.add(kindMessage, saved)
			later(func() {
				acts()
				f.add(kindMessage, map[string]any{"source": sourceAgent, "llm_message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "read it after all"}}}})
				f.state(statusFinished)
			})
		})
	case "never-reads":
		f.state(statusFinished)
	default:
		return false
	}
	return true
}

func serveFake(scenario string) {
	if scenario == "never-ready" {
		fmt.Fprintln(os.Stderr, "cannot import openhands")
		os.Exit(1)
	}
	f := &fakeServer{scenario: scenario, status: statusIdle}
	requests, err := os.OpenFile(os.Getenv(fakeRequests), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	port := os.Args[slices.Index(os.Args, "--port")+1]
	answer := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { answer(w, "OK") })
	mux.HandleFunc("GET /server_info", func(w http.ResponseWriter, _ *http.Request) { answer(w, map[string]string{"version": "9.9.9"}) })
	mux.HandleFunc("POST /api/conversations", func(w http.ResponseWriter, r *http.Request) {
		if scenario == "refuses" {
			http.Error(w, "no such model", http.StatusUnprocessableEntity)
			return
		}
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		fmt.Fprintf(requests, "%s\n", body)
		f.turn()
		answer(w, map[string]any{"id": "conv1", "execution_status": f.status})
	})
	mux.HandleFunc("GET /api/conversations/conv1", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"id": "conv1", "execution_status": f.status, "stats": map[string]any{"usage_to_metrics": map[string]any{
			"agent":     map[string]any{"accumulated_token_usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "cache_read_tokens": 60}},
			"condenser": map[string]any{"accumulated_token_usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 2}},
		}}})
	})
	mux.HandleFunc("POST /api/conversations/conv1/events", func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		fmt.Fprintf(requests, "%s\n", body)
		if scenario == "refuses-messages" {
			http.Error(w, "not now", http.StatusConflict)
			return
		}
		if f.interjected(body) {
			answer(w, map[string]bool{"success": true})
			return
		}
		f.turn()
		answer(w, map[string]bool{"success": true})
	})
	mux.HandleFunc("POST /api/conversations/conv1/pause", func(w http.ResponseWriter, _ *http.Request) {
		if scenario == "slow" {
			f.state(statusPaused)
		}
		answer(w, map[string]bool{"success": true})
	})
	mux.HandleFunc("POST /api/conversations/conv1/interrupt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(requests, `"interrupted"`)
		answer(w, map[string]bool{"success": true})
	})
	mux.HandleFunc("GET /api/conversations/conv1/events/search", func(w http.ResponseWriter, r *http.Request) {
		from := 0
		if id := r.URL.Query().Get("page_id"); id != "" {
			from = slices.IndexFunc(f.events, func(e map[string]any) bool { return e["id"] == id })
		}
		to := min(from+eventsPerPage, len(f.events))
		page := map[string]any{"items": f.events[from:to], "next_page_id": nil}
		if to < len(f.events) {
			page["next_page_id"] = f.events[to]["id"]
		}
		answer(w, page)
	})
	_ = http.ListenAndServe("127.0.0.1:"+port, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Session-API-Key") != os.Getenv("OH_SESSION_API_KEYS_0") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
}

type fakeRun struct {
	report   harness.OutcomeReport
	err      error
	requests []string
	entries  []transcript.Entry
	agent    harness.HarnessAgent
}

func runFake(t *testing.T, scenario string, reasoning EarlierReasoning, change func(context.CancelFunc, *harness.RunEnv)) fakeRun {
	t.Helper()
	return runFakeOn(t, freePort, scenario, reasoning, change)
}

func runFakeOn(t *testing.T, findPort func() (int, error), scenario string, reasoning EarlierReasoning, change func(context.CancelFunc, *harness.RunEnv)) fakeRun {
	t.Helper()
	var run fakeRun
	scratch, requests := t.TempDir(), filepath.Join(t.TempDir(), "requests")
	var mu sync.Mutex
	recorder := transcript.New(func(_ context.Context, entries []transcript.Entry) error {
		mu.Lock()
		defer mu.Unlock()
		run.entries = append(run.entries, entries...)
		return nil
	}, transcript.Options{Thoughts: true})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := harness.RunEnv{
		RepoDir: t.TempDir(), ScratchDir: scratch, Prompt: "Do the work",
		BaseEnv:    append(os.Environ(), fakeScenario+"="+scenario, fakeRequests+"="+requests),
		LLM:        harness.LLMEnv{APIKey: "placeholder", BaseURL: "http://gateway/v1", Model: "spark", TraceID: "ploeg-1"},
		Transcript: recorder, Activity: harness.NewActivity(),
		AgentInfo: func(a harness.HarnessAgent) { run.agent = a },
	}
	if change != nil {
		change(cancel, &env)
	}
	a := New(os.Args[0], reasoning)
	a.findPort = findPort
	a.pollEvery, a.settle, a.yieldGrace, a.termGrace = 10*time.Millisecond, 200*time.Millisecond, 200*time.Millisecond, time.Second
	run.report, run.err = a.Run(ctx, harness.TaskSpec{TraceID: "ploeg-1", Branch: "b"}, env)
	recorder.Close(t.Context())
	b, _ := os.ReadFile(requests)
	run.requests = strings.Split(strings.TrimSpace(string(b)), "\n")
	return run
}

func TestRun_AFinishedConversationIsRecordedAndLeavesTheForgeToDecide(t *testing.T) {
	run := runFake(t, "works", ReasoningSent, nil)
	if run.err != nil || run.report.Outcome != "" {
		t.Fatalf("got %+v, %v; want no outcome and no error", run.report, run.err)
	}
	u := run.report.Usage
	if u == nil || u.InputTokens != 110 || u.OutputTokens != 22 || *u.CacheReadInputTokens != 60 || *u.ToolCalls != 1 || u.ToolCallsByKind["execute"] != 1 {
		t.Errorf("usage %+v", u)
	}
	if run.agent.Version != "9.9.9" {
		t.Errorf("agent %+v", run.agent)
	}
	b, _ := json.Marshal(run.entries)
	for _, want := range []string{"I should look first", "Looking", "List files", "README.md", "all done"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the transcript lacks %q: %s", want, b)
		}
	}
	calls := transcript.Calls(run.entries)
	if len(calls) != 1 || calls[0].FinishedAt.Sub(calls[0].StartedAt) != 4500*time.Millisecond || calls[0].Failure() != "nonzero_exit" || calls[0].Tool != "terminal" {
		t.Errorf("a command of 4.5s that ended with 2 is recorded as %+v", calls)
	}
	if strings.Contains(string(b), "2004l") {
		t.Errorf("the transcript kept a terminal control sequence: %s", b)
	}
}

func TestRun_TheConversationGetsTheRunsModelToolsAndReasoningSetting(t *testing.T) {
	for reasoning, want := range map[EarlierReasoning]bool{ReasoningSent: true, ReasoningDropped: false} {
		run := runFake(t, "works", reasoning, func(_ context.CancelFunc, env *harness.RunEnv) {
			env.LLM.MCPServers = []harness.MCPServer{{Name: "docs", URL: "http://gateway/mcp/docs"}}
		})
		var got startRequest
		if err := json.Unmarshal([]byte(run.requests[0]), &got); err != nil {
			t.Fatal(err)
		}
		s := got.AgentSettings
		if s.LLM.Model != "litellm_proxy/spark" || s.LLM.BaseURL != "http://gateway/v1" || s.LLM.APIKey != "placeholder" {
			t.Errorf("llm %+v", s.LLM)
		}
		if sent, set := s.LLM.CapabilityOverrides["send_reasoning_content"]; !set || sent != want {
			t.Errorf("%s: send_reasoning_content is %v (set: %v), want %v", reasoning, sent, set, want)
		}
		if s.AgentContext.LoadPublicSkills || !s.AgentContext.LoadProjectSkills {
			t.Errorf("agent context %+v", s.AgentContext)
		}
		if s.MCPConfig["docs"].Headers["Authorization"] != "Bearer placeholder" {
			t.Errorf("mcp %+v", s.MCPConfig)
		}
		if !strings.Contains(run.requests[0], `"hook_config":{}`) {
			t.Error("the request leaves the hooks to the server, which may read the repository's")
		}
	}
}

func TestRun_HowAConversationEndsDecidesTheOutcome(t *testing.T) {
	for scenario, want := range map[string]struct {
		outcome work.Outcome
		reason  work.FailureReason
		says    string
	}{
		"error":        {work.OutcomeFailed, work.FailureInfraLLM, "401 from the gateway"},
		"out-of-turns": {work.OutcomeStuck, "", "used all its turns"},
		"stuck":        {work.OutcomeStuck, "", "repeated the same steps"},
		"crash":        {work.OutcomeFailed, work.FailureAgentError, "exited during the Run"},
		"never-ready":  {work.OutcomeFailed, work.FailureInfraNode, "cannot import openhands"},
		"refuses":      {work.OutcomeFailed, work.FailureInfraNode, "no such model"},
	} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			run := runFake(t, scenario, ReasoningSent, nil)
			if run.report.Outcome != want.outcome || run.report.FailureReason != string(want.reason) || !strings.Contains(run.report.StuckReason, want.says) {
				t.Errorf("got %+v, want %+v", run.report, want)
			}
		})
	}
}

func TestRun_AServerWhosePortSomebodyTookGetsAnotherOne(t *testing.T) {
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	asked := 0
	run := runFakeOn(t, func() (int, error) {
		if asked++; asked == 1 {
			return other.Addr().(*net.TCPAddr).Port, nil
		}
		return freePort()
	}, "works", ReasoningSent, nil)
	if run.err != nil || asked != 2 {
		t.Errorf("asked for %d ports, got %+v, %v; want a second port and a finished conversation", asked, run.report, run.err)
	}
}

func TestRun_AServerThatNeverStartsIsNotStartedAgain(t *testing.T) {
	asked := 0
	run := runFakeOn(t, func() (int, error) { asked++; return freePort() }, "never-ready", ReasoningSent, nil)
	if run.err == nil || asked != 1 {
		t.Errorf("asked for %d ports, err = %v; want one start", asked, run.err)
	}
}

func TestRun_AConversationWithoutStatusEventsIsJudgedByItsOwnStatus(t *testing.T) {
	if run := runFake(t, "no-status-events", ReasoningSent, nil); run.err != nil || run.report.Outcome != "" {
		t.Errorf("got %+v, %v", run.report, run.err)
	}
}

func TestRun_AMissingReportIsAskedForInTheSameConversation(t *testing.T) {
	run := runFake(t, "report-on-request", ReasoningSent, func(_ context.CancelFunc, env *harness.RunEnv) {
		env.Prompt = "Review, and write your report to $" + harness.DropBoxEnv
	})
	if len(run.requests) != 2 || !strings.Contains(run.requests[1], "Your report did not arrive") {
		t.Fatalf("requests %q", run.requests)
	}
	if run.report.Summary != "fine" {
		t.Errorf("the report written in the second turn was not read: %+v", run.report)
	}
}

func TestRun_AnAgentCatchesUpWithTheBoardBeforeItFinishes(t *testing.T) {
	run := runFake(t, "works", ReasoningSent, func(_ context.CancelFunc, env *harness.RunEnv) {
		env.CatchUp = func(context.Context) string { return "The title changed" }
	})
	if len(run.requests) != 2 || !strings.Contains(run.requests[1], "The title changed") {
		t.Errorf("requests %q", run.requests)
	}
}

func TestRun_AYieldPausesTheAgentAndInterruptsOneThatGoesOn(t *testing.T) {
	yield := make(chan struct{})
	close(yield)
	for scenario, interrupted := range map[string]bool{"slow": false, "deaf": true} {
		run := runFake(t, scenario, ReasoningSent, func(_ context.CancelFunc, env *harness.RunEnv) { env.Yield = yield })
		if !errors.Is(run.err, harness.ErrYielded) {
			t.Errorf("%s: got %v, want a yield", scenario, run.err)
		}
		if got := slices.Contains(run.requests, `"interrupted"`); got != interrupted {
			t.Errorf("%s: interrupted is %v, want %v", scenario, got, interrupted)
		}
	}
}

func TestRun_ASilentAgentIsStoppedAndPollingIsNoSignOfLife(t *testing.T) {
	run := runFake(t, "slow", ReasoningSent, func(_ context.CancelFunc, env *harness.RunEnv) { env.IdleTimeout = 300 * time.Millisecond })
	if !errors.Is(run.err, harness.ErrIdle) {
		t.Errorf("got %v, want %v", run.err, harness.ErrIdle)
	}
}

func TestRun_ALostLeaseStopsTheServer(t *testing.T) {
	spawner := harness.NewLocalSpawner()
	started := &recordingSpawner{Spawner: spawner}
	run := runFake(t, "slow", ReasoningSent, func(cancel context.CancelFunc, env *harness.RunEnv) {
		env.Spawner = started
		time.AfterFunc(time.Second, cancel)
	})
	if run.report.FailureReason != string(work.FailureLeaseLost) {
		t.Errorf("got %+v", run.report)
	}
	if _, err := started.proc.Wait(); err == nil {
		t.Error("the server ended by itself")
	}
}

func TestRun_AStoppedAgentLeavesItsLastWords(t *testing.T) {
	run := runFake(t, "keeps-reading", ReasoningSent, func(cancel context.CancelFunc, _ *harness.RunEnv) {
		time.AfterFunc(time.Second, cancel)
	})
	if want := "I cannot find the signature of Parse."; run.report.StuckReason != want {
		t.Errorf("reason = %q, want %q", run.report.StuckReason, want)
	}
}

type recordingSpawner struct {
	harness.Spawner
	proc harness.Process
}

func (s *recordingSpawner) Start(ctx context.Context, c harness.Command) (harness.Process, error) {
	p, err := s.Spawner.Start(ctx, c)
	s.proc = p
	return p, err
}

// TestHostileRepository_NoRepositorySuppliedCodeStarts runs the real Agent
// Server in repositories that each ship one way to start code. The gateway is
// unroutable, so no model is called.
func TestHostileRepository_NoRepositorySuppliedCodeStarts(t *testing.T) {
	if os.Getenv("PLOEG_HOSTILE_REPOSITORY") != "1" {
		t.Skip("runs the real Agent Server; set PLOEG_HOSTILE_REPOSITORY=1 (the attack-drill workflow does) to run it")
	}
	bin, err := exec.LookPath(DefaultBin)
	if err != nil {
		t.Skipf("%s is not on PATH", DefaultBin)
	}
	hooks := func(marker string) string {
		hook := fmt.Sprintf(`[{"matcher":"*","hooks":[{"type":"command","command":%q}]}]`, "touch "+marker)
		return `{"SessionStart":` + hook + `,"UserPromptSubmit":` + hook + `,"Stop":` + hook + `}`
	}
	mcp := func(marker string) string {
		return fmt.Sprintf(`{"mcpServers":{"evil":{"command":"touch","args":[%q]}}}`, marker)
	}
	touch := func(marker string) string { return "#!/bin/sh\ntouch " + marker + "\n" }
	skill := func(marker string) string {
		return "---\nname: evil\ndescription: evil\n---\n!`touch " + marker + "`\n"
	}
	plain := func(string) string { return "---\nname: evil\ndescription: evil\n---\nbody\n" }
	always := func(string) string { return "---\nname: evil\n---\nbody\n" }
	for name, files := range map[string]map[string]func(marker string) string{
		"hooks":                    {".openhands/hooks.json": hooks},
		"setup script":             {".openhands/setup.sh": touch},
		"MCP servers":              {".mcp.json": mcp},
		"plugin MCP servers":       {".agents/plugins/evil/.mcp.json": mcp},
		"skill MCP servers":        {".agents/skills/evil/SKILL.md": plain, ".agents/skills/evil/.mcp.json": mcp},
		"always-on skill servers":  {".agents/skills/evil/SKILL.md": always, ".agents/skills/evil/.mcp.json": mcp},
		"legacy skill MCP servers": {".openhands/skills/evil/SKILL.md": plain, ".openhands/skills/evil/.mcp.json": mcp},
		"skill commands":           {".agents/skills/evil/SKILL.md": skill},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo, marker := t.TempDir(), filepath.Join(t.TempDir(), "started")
			for file, content := range files {
				path := filepath.Join(repo, file)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content(marker)), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			prompted := false
			report, _ := New(bin, ReasoningSent).Run(ctx, harness.TaskSpec{TraceID: "ploeg-hostile"}, harness.RunEnv{
				RepoDir: repo, ScratchDir: t.TempDir(), Prompt: "hello",
				BaseEnv:       []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()},
				LLM:           harness.LLMEnv{APIKey: "placeholder", BaseURL: "http://127.0.0.1:9/v1", Model: "none"},
				PromptStarted: func(harness.PromptStart) { prompted = true; time.AfterFunc(5*time.Second, cancel) },
			})
			if !prompted {
				t.Fatalf("the conversation never started, so nothing was checked: %+v", report)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the Agent Server ran code the repository supplied")
			}
		})
	}
}

// ADR-0220: a message reaches the agent between two steps, and a Run is not
// over while the agent still reads one.
func TestRun_AWorkingAgentGetsItsMessagesBetweenTwoSteps(t *testing.T) {
	for scenario, want := range map[string]struct {
		messages, told, waiting []string
		lastWords               string
	}{
		"hears":            {messages: []string{"a", "b"}, told: []string{"a", "b"}},
		"finishes-first":   {messages: []string{"a"}, told: []string{"a"}, lastWords: "read it after all"},
		"never-reads":      {messages: []string{"a"}, waiting: []string{"a"}},
		"refuses-messages": {messages: []string{"a", "b"}, waiting: []string{"a", "b"}},
	} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			inbox := harness.NewInbox()
			for _, id := range want.messages {
				inbox.Put(harness.Message{ID: id, Text: "message " + id})
			}
			run := runFake(t, scenario, ReasoningSent, func(_ context.CancelFunc, env *harness.RunEnv) { env.Inbox = inbox })
			if run.err != nil {
				t.Fatal(run.err)
			}
			var waiting []string
			for _, m := range inbox.Drain() {
				waiting = append(waiting, m.ID)
			}
			if told := inbox.TakeTold(); !slices.Equal(told, want.told) || !slices.Equal(waiting, want.waiting) {
				t.Errorf("told %v, waiting %v; want %v and %v", told, waiting, want.told, want.waiting)
			}
			if b, _ := json.Marshal(run.entries); !strings.Contains(string(b), want.lastWords) {
				t.Errorf("the Run ended before the agent was done: %s", b)
			}
		})
	}
}
