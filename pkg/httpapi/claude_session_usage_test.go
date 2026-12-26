package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

func TestTheStopHookCountsEachMessageOnceAndSubagentsToo(t *testing.T) {
	for _, tool := range []string{"sh", "jq", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not available", tool)
		}
	}
	work := t.TempDir()
	workspace := filepath.Join(work, "workspace")
	gitIn(t, "", "init", "-q", workspace)
	transcript := filepath.Join(work, "session.jsonl")
	subagents := filepath.Join(work, "session", "subagents")
	if err := os.MkdirAll(subagents, 0o700); err != nil {
		t.Fatal(err)
	}
	first := `{"type":"assistant","message":{"id":"m1","model":"claude-a","usage":{"input_tokens":3,"output_tokens":5,"cache_read_input_tokens":100,"cache_creation_input_tokens":7},"content":[%]}}`
	write := func(path string, lines ...string) {
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(transcript,
		`{"type":"user","message":{"role":"user","content":"go"}}`,
		strings.Replace(first, "%", `{"type":"text","text":"reading"}`, 1),
		strings.Replace(first, "%", `{"type":"tool_use","id":"t1","name":"Read"}`, 1),
		`{"type":"assistant","message":{"id":"s1","model":"<synthetic>","usage":{"input_tokens":9},"content":[]}}`,
		`{"type":"assistant","message":{"id":"m2"`)
	write(filepath.Join(subagents, "agent-1.jsonl"),
		`{"type":"assistant","message":{"id":"m3","model":"claude-b","usage":{"input_tokens":1,"output_tokens":2},"content":[{"type":"tool_use","id":"t2","name":"mcp__x__y"}]}}`)

	cmd := exec.Command(filepath.Join(repoRoot(t), "ops/claude-runner/claude-home/hooks/save-final-message"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "CLAUDE_PROJECT_DIR=" + workspace}
	cmd.Stdin = strings.NewReader(`{"last_assistant_message":"done","transcript_path":"` + transcript + `"}`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hook failed: %v: %s", err, out)
	}

	if message, err := os.ReadFile(filepath.Join(workspace, ".git", "ploeg-final-message")); err != nil || string(message) != "done\n" {
		t.Fatalf("final message = %q, %v", message, err)
	}
	raw, err := os.ReadFile(filepath.Join(workspace, ".git", "ploeg-usage"))
	if err != nil {
		t.Fatal(err)
	}
	var got harness.Usage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.InputTokens != 4 || got.OutputTokens != 7 || *got.CacheReadInputTokens != 100 || *got.CacheCreationInputTokens != 7 ||
		*got.Turns != 2 || *got.ToolCalls != 2 || !reflect.DeepEqual(got.ToolCallsByKind, map[string]int64{"read": 1, "other": 1}) {
		t.Fatalf("usage = %s", raw)
	}
	if len(got.ModelUsage) != 2 || *got.ModelUsage["claude-b"].OutputTokens != 2 {
		t.Fatalf("usage by model = %s", raw)
	}
}

func TestSessionUsageKeepsCountsAndDropsWhatItCannotTrust(t *testing.T) {
	kept := sessionUsage(json.RawMessage(`{"inputTokens":1,"outputTokens":2,"costUsd":4.5,"sessionId":"x","modelUsage":{"claude-a":{"inputTokens":1,"costUsd":4.5}}}`))
	if string(kept) != `{"inputTokens":1,"outputTokens":2,"modelUsage":{"claude-a":{"inputTokens":1}}}` {
		t.Fatalf("kept = %s", kept)
	}
	for _, raw := range []string{"", "null", `"text"`, `{"inputTokens":"many"}`, `{"inputTokens":-1}`, `{"toolCallsByKind":{"read":-1}}`,
		`{"modelUsage":{"claude-a":{"outputTokens":-1}}}`, `{"sessionId":"` + strings.Repeat("x", maxSessionUsageBytes) + `"}`} {
		if got := sessionUsage(json.RawMessage(raw)); got != nil {
			t.Errorf("sessionUsage(%.60s) = %s, want none", raw, got)
		}
	}
}

func TestAClientCarriedRunRecordsTheUsageItsRunnerReports(t *testing.T) {
	for name, tc := range map[string]struct{ usage, want string }{
		"readable":   {`{"inputTokens":12,"outputTokens":34,"turns":3}`, "34"},
		"unreadable": {`{"outputTokens":"many"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			reset(t)
			s, token := clientCarriedServer(t)
			s.ClaudeSessions.Verifier = fakeSessionVerifier{claims: sessionClaims("runner1")}
			_, runToken := claimedClientRun(t, s, token, "1409")
			if code := recordSession(t, s.Handler(), runToken, testEnvironment, "session_runner1"); code != http.StatusNoContent {
				t.Fatalf("record session: %d", code)
			}
			if code := runnerReport(t, s, `{"exitReason":"completed","finalMessage":"{\"outcome\":\"no_change_needed\",\"summary\":\"nothing\"}","usage":`+tc.usage+`}`); code != http.StatusNoContent {
				t.Fatalf("report: %d", code)
			}
			var state, output string
			if err := testPool.QueryRow(context.Background(), `
				SELECT state, COALESCE(usage->>'outputTokens', '') FROM agent_runs WHERE run_token = $1`, runToken).Scan(&state, &output); err != nil {
				t.Fatal(err)
			}
			if state != "finished" || output != tc.want {
				t.Fatalf("run is %s with outputTokens %q, want %q", state, output, tc.want)
			}
		})
	}
}
