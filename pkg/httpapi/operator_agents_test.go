package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestOperatorReadsToolCallsAndAgentsWithoutReadingContent(t *testing.T) {
	reset(t)
	ctx := context.Background()
	for id, team := range map[string]string{"7101": "silver", "7102": "gold"} {
		if _, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: id, Team: team, Title: "Steps"}); err != nil {
			t.Fatal(err)
		}
	}
	runs := map[string]string{}
	for _, team := range []string{"silver", "gold"} {
		run, err := testStore.Claim(ctx, team, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now().UTC().Add(-time.Minute)
		if _, err := testStore.AppendTranscript(ctx, run.RunToken, []transcript.Entry{
			{Seq: 1, At: at, Kind: transcript.KindToolCall, ToolCallID: "a", Tool: "terminal", ToolKind: "execute", Status: "completed", Input: "php SECRET-ARGUMENT"},
			{Seq: 2, At: at, Kind: transcript.KindToolOutput, ToolCallID: "a", Text: "bash: php: command not found\n\nExit code: 127"},
			{Seq: 3, At: at, Kind: transcript.KindToolCall, ToolCallID: "b", Tool: "terminal", ToolKind: "execute", Status: "in_progress", Input: "git status"},
		}); err != nil {
			t.Fatal(err)
		}
		list, _, err := testStore.OperatorRuns(ctx, store.OperatorRunFilter{Team: team, Limit: 1})
		if err != nil || len(list) != 1 {
			t.Fatalf("runs of %s: %v %+v", team, err, list)
		}
		runs[team] = list[0].ID
	}
	path, err := filepath.Abs("../../docs/contracts/operator-api.v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	schema, err := jsonschema.NewCompiler().Compile(path)
	if err != nil {
		t.Fatal(err)
	}
	consumers, token := operatorTestConsumers(t, []string{"silver"}, false)
	s := &Server{Store: testStore, OperatorConfig: OperatorConfig{Consumers: consumers, Teams: map[string][]string{"silver": {"builder"}, "gold": {"writer"}}}}
	get := func(endpoint string, want int, into any) {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/operator/"+endpoint, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d %s", endpoint, w.Code, w.Body)
		}
		instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(w.Body.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(instance); err != nil {
			t.Fatalf("%s violates published schema: %v\n%s", endpoint, err, w.Body)
		}
		if bytes.Contains(w.Body.Bytes(), []byte("SECRET-ARGUMENT")) {
			t.Fatalf("%s tells what an agent ran: %s", endpoint, w.Body)
		}
		if into != nil {
			if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
				t.Fatal(err)
			}
		}
	}
	calls := "runs/" + runs["silver"] + "/tool-calls"
	var page toolCallsResponse
	get(calls, 200, &page)
	if page.UpToDate || len(page.ToolCalls) != 0 {
		t.Errorf("before Ploeg read the transcript the page is %+v", page)
	}
	if _, err := testStore.ReadToolCalls(ctx, 10); err != nil {
		t.Fatal(err)
	}
	get(calls+"?show=failed", 200, &page)
	if !page.UpToDate || len(page.ToolCalls) != 1 || page.ToolCalls[0].Failure != "command_not_found" || page.ToolCalls[0].MissingProgram != "php" {
		t.Errorf("failed calls = %+v", page)
	}
	get(calls+"?limit=1", 200, &page)
	if !page.HasMore || page.NextAfter != 1 {
		t.Errorf("first page = %+v", page)
	}
	page = toolCallsResponse{}
	get(calls+"?limit=1&after=1", 200, &page)
	if page.HasMore || len(page.ToolCalls) != 1 || page.ToolCalls[0].FinishedAt != nil {
		t.Errorf("second page = %+v", page)
	}
	var agents agentsResponse
	get("agents?window=24h&team=silver", 200, &agents)
	if len(agents.Agents) != 1 || agents.Agents[0].Runs != 1 || agents.Agents[0].Calls != 2 || agents.Agents[0].FailedCalls != 1 || len(agents.Agents[0].MissingPrograms) != 1 {
		t.Errorf("agents = %+v", agents.Agents)
	}
	for endpoint, want := range map[string]int{
		"runs/" + runs["gold"] + "/tool-calls": 404, calls + "?show=text": 400, calls + "?limit=501": 400, calls + "?after=x": 400, calls + "?page=1": 400,
		"agents?team=gold": 403, "agents?window=1y": 400, "agents?team=": 400,
	} {
		get(endpoint, want, nil)
	}
}
