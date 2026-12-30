package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func seedStepsRun(t *testing.T, externalID, team string) string {
	t.Helper()
	ctx := context.Background()
	if _, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: externalID, Team: team, Title: "Steps " + externalID}); err != nil {
		t.Fatal(err)
	}
	run, err := testStore.Claim(ctx, team, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Minute)
	entry := func(seq int64, id, status, input, tool string) transcript.Entry {
		return transcript.Entry{Seq: seq, At: at.Add(time.Duration(seq) * time.Second), Kind: transcript.KindToolCall, ToolCallID: id, Tool: tool, ToolKind: "execute", Status: status, Input: input}
	}
	output := func(seq int64, id, text string) transcript.Entry {
		return transcript.Entry{Seq: seq, At: at.Add(time.Duration(seq) * time.Second), Kind: transcript.KindToolOutput, ToolCallID: id, Text: text}
	}
	entries := []transcript.Entry{
		entry(1, "a", "completed", "git status", "terminal"), output(2, "a", "clean\n\nExit code: 0"),
		entry(3, "b", "in_progress", "python3 -m json.tool data.json", "terminal"),
		entry(4, "b", "completed", "python3 -m json.tool data.json", "terminal"), output(5, "b", "bash: python3: command not found\n\nExit code: 127"),
		entry(6, "c", "completed", "frontend", "invoke_skill"),
	}
	if _, err := testStore.AppendTranscript(ctx, run.RunToken, entries); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.ReadToolCalls(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(work.OutcomeStuck, "stuck", "it needs a person", nil, nil, nil)); err != nil {
		t.Fatal(err)
	}
	runs, _, err := testStore.OperatorRuns(ctx, store.OperatorRunFilter{Team: team, Limit: 1})
	if err != nil || len(runs) != 1 {
		t.Fatalf("newest %s Run: %v %+v", team, err, runs)
	}
	return runs[0].ID
}

func TestRunStepsSayWhatAnAgentRanIntoWithinTheConsumersTeams(t *testing.T) {
	silver, gold := seedStepsRun(t, "2201", "silver"), seedStepsRun(t, "2202", "gold")
	handler, token := ploegdFor(t, true)
	cs := connect(t, handler, token)

	failed, res := call[runStepsOut](t, cs, "ploeg_run_steps", map[string]any{"runId": silver})
	if res.IsError || len(failed.Steps) != 1 {
		t.Fatalf("failed steps: %s %+v", textOf(res), failed)
	}
	step := failed.Steps[0]
	if step.Failure != "command_not_found" || step.MissingProgram != "python3" || step.Tool != "terminal" || step.ExitCode == nil || *step.ExitCode != 127 || step.Seconds != 1 {
		t.Errorf("step = %+v", step)
	}
	if step.Untrusted == nil || !strings.Contains(step.Untrusted.Input, "json.tool") || !strings.Contains(step.Untrusted.Output, "python3: command not found") {
		t.Errorf("the step does not say what was run and what it answered: %+v", step.Untrusted)
	}
	if !strings.Contains(failed.Summary, "1 command_not_found") || !failed.UpToDate {
		t.Errorf("summary %q, up to date %v", failed.Summary, failed.UpToDate)
	}

	skills, _ := call[runStepsOut](t, cs, "ploeg_run_steps", map[string]any{"runId": silver, "show": "skills"})
	if len(skills.Steps) != 1 || skills.Steps[0].Skill != "frontend" {
		t.Errorf("opened skills = %+v", skills.Steps)
	}
	all, _ := call[runStepsOut](t, cs, "ploeg_run_steps", map[string]any{"runId": silver, "show": "all", "limit": 2})
	if len(all.Steps) != 2 || !all.More || all.Steps[1].Untrusted != nil {
		t.Errorf("all steps = %+v", all)
	}
	if _, res := call[runStepsOut](t, cs, "ploeg_run_steps", map[string]any{"runId": gold}); !res.IsError || !strings.Contains(textOf(res), "not found") {
		t.Errorf("a silver consumer read a gold Run's steps: %s", textOf(res))
	}
	if _, res := call[runStepsOut](t, cs, "ploeg_run_steps", map[string]any{"runId": silver, "show": "secrets"}); !res.IsError {
		t.Error("an unknown show was accepted")
	}
}

func TestRunStepsLeaveOutTextsForAConsumerThatMayNotReadThem(t *testing.T) {
	run := seedStepsRun(t, "2205", "silver")
	handler, token := ploegd(t)
	got, res := call[runStepsOut](t, connect(t, handler, token), "ploeg_run_steps", map[string]any{"runId": run})
	if res.IsError || len(got.Steps) != 1 || got.Steps[0].Failure != "command_not_found" || got.Steps[0].Untrusted != nil {
		t.Fatalf("steps = %+v, %s", got, textOf(res))
	}
	if !strings.Contains(got.Summary, "may not read what agents ran") {
		t.Errorf("the summary does not say that texts are missing: %q", got.Summary)
	}
}

func TestAgentsSayWhatGoesWrongPerAgentWithinTheConsumersTeams(t *testing.T) {
	seedStepsRun(t, "2203", "silver")
	seedStepsRun(t, "2204", "gold")
	handler, token := ploegd(t)
	cs := connect(t, handler, token)
	got, res := call[agentsOut](t, cs, "ploeg_agents", map[string]any{"window": "24h"})
	if res.IsError || got.Window != "24h" || len(got.Agents) == 0 {
		t.Fatalf("agents: %s %+v", textOf(res), got)
	}
	a := got.Agents[0]
	if a.Runs == 0 || a.StuckRuns == 0 || a.Calls != 3*a.Runs && a.Calls < 3 || a.FailedCalls == 0 {
		t.Errorf("agent = %+v", a)
	}
	if len(a.Failures) != 1 || a.Failures[0].Reason != "command_not_found" || a.Failures[0].Program != "python3" || a.Failures[0].Calls != a.FailedCalls {
		t.Errorf("failures = %+v", a.Failures)
	}
	if len(a.MissingPrograms) != 1 || a.MissingPrograms[0].Program != "python3" || len(a.Skills) != 1 || a.Skills[0].Name != "frontend" || a.Skills[0].Opened == 0 {
		t.Errorf("missing %+v, skills %+v", a.MissingPrograms, a.Skills)
	}
	if _, res := call[agentsOut](t, cs, "ploeg_agents", map[string]any{"team": "gold"}); !res.IsError {
		t.Error("a silver consumer read how agents did in Team gold")
	}
}
