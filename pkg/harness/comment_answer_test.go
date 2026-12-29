package harness

import (
	"slices"
	"strings"
	"testing"
)

func TestAnAgentsAnswersToCommentsSurviveHowItWroteThem(t *testing.T) {
	report, err := DecodeReport([]byte(`{"solution": "kept", "commentAnswers": [
		{"commentId": "1801", "answer": "It is 9.50 now."},
		{"commentId": 1802, "answer": "Yes, on purpose."},
		{"commentId": "1803", "answer": ` + `"` + strings.Repeat("a", MaxCommentAnswerLen+1) + `"},
		{"commentId": "1804", "answer": ["no", "text"]},
		{"commentId": {"id": 1805}, "answer": "x"},
		{"answer": "to nobody"},
		"plain text"
	]}`))
	if err != nil {
		t.Fatal(err)
	}

	got := MergeDropBox(OutcomeReport{}, report)

	if got.Solution != "kept" {
		t.Errorf("solution = %q, want what stands beside a broken answer kept", got.Solution)
	}
	var ids []string
	for _, a := range got.CommentAnswers {
		ids = append(ids, a.CommentID)
	}
	if want := []string{"1801", "1802", "1803"}; !slices.Equal(ids, want) {
		t.Fatalf("answered comments = %q, want %q", ids, want)
	}
	if last := got.CommentAnswers[2].Answer; !strings.HasSuffix(last, "…") || len([]rune(last)) != MaxCommentAnswerLen {
		t.Errorf("an answer that is too long has %d characters, want it cut and not lost", len([]rune(last)))
	}
	if err := ValidateBlackboard(got); err != nil {
		t.Errorf("ploegd refuses what the worker kept: %v", err)
	}
}
