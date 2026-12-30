package harness

import (
	"strings"
	"testing"
)

func TestAWritersProofSurvivesHowItWroteIt(t *testing.T) {
	report, err := DecodeReport([]byte(`{"solution": "kept", "doneWhen": [
		{"criterion": "An order can be saved", "proof": "saves an order", "where": "/orders, \"Order saved\""},
		{"criterion": "` + strings.Repeat("a", MaxDoneWhenLen+1) + `"},
		{"proof": "of nothing"},
		{"criterion": ["no", "text"]},
		"plain text"
	]}`))
	if err != nil {
		t.Fatal(err)
	}

	got := MergeDropBox(OutcomeReport{}, report)

	if got.Solution != "kept" || len(got.DoneWhen) != 2 {
		t.Fatalf("solution = %q, done when = %+v, want what stands beside a broken row kept", got.Solution, got.DoneWhen)
	}
	if got.DoneWhen[0] != (DoneWhen{Criterion: "An order can be saved", Proof: "saves an order", Where: `/orders, "Order saved"`}) {
		t.Errorf("first row = %+v", got.DoneWhen[0])
	}
	if cut := got.DoneWhen[1].Criterion; !strings.HasSuffix(cut, "…") || len([]rune(cut)) != MaxDoneWhenLen {
		t.Errorf("a text that is too long has %d characters, want it cut and not lost", len([]rune(cut)))
	}
	if err := ValidateBlackboard(got); err != nil {
		t.Errorf("ploegd refuses what the worker kept: %v", err)
	}
}

func TestPloegdRefusesProofNoWorkerWouldSend(t *testing.T) {
	for name, rows := range map[string][]DoneWhen{
		"no criterion":    {{Proof: "a test"}},
		"a text too long": {{Criterion: "c", Where: strings.Repeat("a", MaxDoneWhenLen+1)}},
		"too many rows":   make([]DoneWhen, MaxDoneWhen+1),
	} {
		if ValidateBlackboard(OutcomeReport{DoneWhen: rows}) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}
