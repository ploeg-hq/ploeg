package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestARunKeepsTheFirstEquipmentItsWorkerReports(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	if _, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: "run-equipment", Team: "silver", Title: "equipped"}); err != nil {
		t.Fatal(err)
	}
	claimed, err := testStore.Claim(ctx, "silver", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var runID int64
	if err := testStore.pool.QueryRow(ctx, `SELECT id FROM agent_runs WHERE run_token = $1`, claimed.RunToken).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		run, err := testStore.OperatorRun(ctx, runID, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if body := read(); strings.Contains(body, `"equipment"`) {
		t.Fatalf("a Run whose worker reported nothing has equipment: %s", body)
	}
	for _, name := range []string{"first", "second"} {
		cp := work.Checkpoint{Phase: work.PhasePromptStarted, Equipment: &work.RunEquipment{
			Skills:       []work.EquippedSkill{{Name: name, Source: work.SkillFromPloeg}, {Name: "nameless source"}},
			Instructions: []string{"AGENTS.md"},
		}}
		if err := testStore.Checkpoint(ctx, claimed.RunToken, cp); err != nil {
			t.Fatal(err)
		}
	}
	want := `"equipment":{"skills":[{"name":"first","source":"ploeg"}],"tools":[],"plugins":[],"instructions":["AGENTS.md"],"omitted":1}`
	if body := read(); !strings.Contains(body, want) {
		t.Fatalf("run = %s, want %s", body, want)
	}
}
