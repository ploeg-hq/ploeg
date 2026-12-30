package store

import (
	"context"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func toolCallEntries(from int64, id, status, output string) []transcript.Entry {
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC).Add(time.Duration(from) * time.Second)
	return []transcript.Entry{
		{Seq: from, At: at, Kind: transcript.KindToolCall, ToolCallID: id, Tool: "terminal", ToolKind: "execute", Status: "in_progress", Input: "python3 -V"},
		{Seq: from + 1, At: at.Add(2 * time.Second), Kind: transcript.KindToolCall, ToolCallID: id, Tool: "terminal", ToolKind: "execute", Status: status, Input: "python3 -V"},
		{Seq: from + 2, At: at.Add(2 * time.Second), Kind: transcript.KindToolOutput, ToolCallID: id, Text: output},
	}
}

func storedFailures(t *testing.T, runID int64) map[string]string {
	t.Helper()
	rows, err := testStore.pool.Query(context.Background(), `SELECT call_id, failure FROM run_tool_calls WHERE run_id = $1`, runID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, failure string
		if err := rows.Scan(&id, &failure); err != nil {
			t.Fatal(err)
		}
		out[id] = failure
	}
	return out
}

func readToolCalls(t *testing.T, want int) {
	t.Helper()
	if got, err := testStore.ReadToolCalls(context.Background(), 10); err != nil || got != want {
		t.Fatalf("read the tool calls of %d Runs, %v; want %d", got, err, want)
	}
}

func TestToolCallsFollowATranscriptAndAreReadAgainByANewerReader(t *testing.T) {
	token, id := claimTranscriptRun(t)
	ctx := context.Background()
	first := toolCallEntries(1, "a", "completed", "bash: python3: command not found\n\nExit code: 127")
	if _, err := testStore.AppendTranscript(ctx, token, first[:1]); err != nil {
		t.Fatal(err)
	}
	readToolCalls(t, 1)
	if got := storedFailures(t, id); len(got) != 1 || got["a"] != "" {
		t.Fatalf("a call that still works is stored as %v", got)
	}
	readToolCalls(t, 0)

	if _, err := testStore.AppendTranscript(ctx, token, append(first[1:], toolCallEntries(4, "b", "completed", "Python 3.12\n\nExit code: 0")...)); err != nil {
		t.Fatal(err)
	}
	readToolCalls(t, 1)
	if got := storedFailures(t, id); got["a"] != "command_not_found" || got["b"] != "" || len(got) != 2 {
		t.Fatalf("stored %v", got)
	}
	var missing, program string
	var took time.Duration
	if err := testStore.pool.QueryRow(ctx, `SELECT missing_program, program, finished_at - started_at FROM run_tool_calls WHERE run_id = $1 AND call_id = 'a'`, id).Scan(&missing, &program, &took); err != nil {
		t.Fatal(err)
	}
	if missing != "python3" || program != "python3" || took != 2*time.Second {
		t.Errorf("missing %q, program %q, took %v", missing, program, took)
	}

	if _, err := testStore.pool.Exec(ctx, `UPDATE run_tool_calls SET failure = 'as an older reader saw it' WHERE run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.pool.Exec(ctx, `UPDATE run_transcript_totals SET calls_reader = calls_reader - 1 WHERE run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	readToolCalls(t, 1)
	if got := storedFailures(t, id); got["a"] != "command_not_found" || got["b"] != "" {
		t.Errorf("after a newer reader the calls are %v", got)
	}
}

func TestOfferedSkillsAndToolsAreRowsOfTheirRun(t *testing.T) {
	token, id := claimTranscriptRun(t)
	ctx := context.Background()
	tx, err := testStore.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := recordRunEquipment(ctx, tx, token, work.RunEquipment{
		Skills: []work.EquippedSkill{{Name: "frontend", Source: work.SkillFromRepository, From: ".agents/skills"}},
		Tools:  []work.EquippedTool{{Name: "docs", Source: work.ToolsFromRegistry}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var skill, from, tool string
	if err := testStore.pool.QueryRow(ctx, `SELECT s.name, s.comes_from, t.name FROM run_offered_skills s JOIN run_offered_tools t USING (run_id) WHERE run_id = $1`, id).Scan(&skill, &from, &tool); err != nil {
		t.Fatal(err)
	}
	if skill != "frontend" || from != ".agents/skills" || tool != "docs" {
		t.Errorf("offered %q from %q and %q", skill, from, tool)
	}
}
