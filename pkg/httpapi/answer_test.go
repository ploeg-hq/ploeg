package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type answerTaken struct {
	AnswerTaken struct {
		WorkItemID string `json:"workItemId"`
		State      string `json:"state"`
		By         string `json:"by"`
		TaskDone   bool   `json:"taskDone"`
		Replayed   bool   `json:"replayed"`
	} `json:"answerTaken"`
}

func (f ownWorkFixture) answered(t *testing.T, provider, externalID string) string {
	t.Helper()
	ctx := context.Background()
	id, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: provider, ExternalID: externalID, Team: "bronze", Title: "Which checks block a merge?"})
	if err != nil {
		t.Fatal(err)
	}
	shift, err := testStore.OpenShift(ctx, id, "bronze", "agent/"+externalID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := testStore.CloseShiftAndSettle(ctx, shift, 0, store.CloseReasonNothingChanged, work.StateNeedsHuman, "the writer answered"); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10)
}

func (f ownWorkFixture) takes(t *testing.T, id string) answerTaken {
	t.Helper()
	w := f.post(t, "/api/v1/operator/work-items/"+id+"/take-answer", "robin", nil)
	var got answerTaken
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("take-answer: %d %s, %v", w.Code, w.Body, err)
	}
	return got
}

func (f ownWorkFixture) awaitsAnswerTaken(t *testing.T, id string) bool {
	t.Helper()
	var detail struct {
		Item store.OperatorItem `json:"item"`
	}
	if err := json.Unmarshal(operatorSchemaGET(t, f.server, f.token, "work-items/"+id), &detail); err != nil {
		t.Fatal(err)
	}
	return detail.Item.AwaitsAnswerTaken
}

func TestAPersonTakesTheAnswerOfATrackerTask(t *testing.T) {
	f := newOwnWorkFixture(t)
	id := f.answered(t, "clickup", "open")
	if !f.awaitsAnswerTaken(t, id) {
		t.Error("the Work Item does not say that its answer waits")
	}

	got := f.takes(t, id).AnswerTaken

	if got.WorkItemID != id || got.State != "done" || got.By != "robin" || !got.TaskDone || got.Replayed {
		t.Errorf("answer taken = %+v", got)
	}
	if moved := f.tracker.movedTo(); !slices.Equal(moved, []work.State{work.StateDone}) || f.tracker.commented != 0 {
		t.Errorf("the task moved to %v with %d comments", moved, f.tracker.commented)
	}
	if f.awaitsAnswerTaken(t, id) {
		t.Error("the answer still waits after it was taken")
	}
	if again := f.takes(t, id).AnswerTaken; !again.Replayed || again.TaskDone {
		t.Errorf("taking it twice = %+v", again)
	}
	if moved := f.tracker.movedTo(); len(moved) != 1 {
		t.Errorf("a repeat moved the task again: %v", moved)
	}
}

func TestATaskStaysOpenWhereAMergeLeavesItOpen(t *testing.T) {
	f := newOwnWorkFixture(t)
	f.server.OwnWork.MarkTrackerDone = false
	if got := f.takes(t, f.answered(t, "clickup", "open")).AnswerTaken; got.State != "done" || got.TaskDone {
		t.Errorf("answer taken = %+v", got)
	}
	if moved := f.tracker.movedTo(); len(moved) != 0 {
		t.Errorf("the task moved to %v", moved)
	}
}

func TestAnAnswerWithoutATaskIsTaken(t *testing.T) {
	f := newOwnWorkFixture(t)
	if got := f.takes(t, f.answered(t, work.ProviderManual, "which-checks")).AnswerTaken; got.State != "done" || got.TaskDone {
		t.Errorf("answer taken = %+v", got)
	}
}

func TestWhatHasNoAnswerCannotBeTaken(t *testing.T) {
	f := newOwnWorkFixture(t)
	own := f.does(t, ownWorkPath, "robin", titledOwnWork("r1"), http.StatusCreated)
	f.refuses(t, "/api/v1/operator/work-items/"+own.OwnWork.WorkItemID+"/take-answer", "robin", nil, 409, "no_answer_to_take")
	f.refuses(t, "/api/v1/operator/work-items/999999/take-answer", "robin", nil, 404, "not_found")
}
