package httpapi

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/boardview"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

func TestReviewThreadsThatDoNotFitAreCountedForTheReader(t *testing.T) {
	var threads []provider.ReviewThread
	for i := range 40 {
		threads = append(threads, provider.ReviewThread{ID: fmt.Sprint(i), URL: fmt.Sprintf("https://forge.example/t/%d", i), Resolved: i != 39,
			Comments: []provider.ThreadComment{{Author: "review-bot", Body: strings.Repeat("long story ", 400)}}})
	}
	briefing := threadsBriefing(store.PullRequestSnapshot{Threads: threads}, 1)
	text, section := boardview.Findings(briefing)
	if strings.Contains(text, "(truncated)") || section.Omitted != 0 {
		t.Error("the briefing cut the threads a second time")
	}
	if !strings.Contains(text, "40 review thread(s)") || !strings.Contains(text, "of them do not fit here") {
		t.Errorf("the reader is not told what is missing:\n%.400s", text)
	}
	if first := strings.Index(text, "https://forge.example/t/39"); first < 0 || first > strings.Index(text, "https://forge.example/t/0") {
		t.Error("the open thread does not come first")
	}
}

func TestAReaderHearsWhenTheReviewThreadsCouldNotBeRead(t *testing.T) {
	if got := reviewThreadsIn(t, threadsBriefing(store.PullRequestSnapshot{ThreadsUnread: true}, 1)); !strings.Contains(got, "could not read the review threads") {
		t.Errorf("briefing = %q", got)
	}
	if got := threadsBriefing(store.PullRequestSnapshot{}, 1); got != nil {
		t.Errorf("a pull request without threads is briefed with %+v", got)
	}
}

func TestVisibleTextIsWhatAPersonSeesBeforeOpeningAnything(t *testing.T) {
	for body, want := range map[string]string{
		"<!-- id -->Finding": "Finding",
		"<details><summary>log</summary>rg</details>\nFinding": "Finding",
		"A<details open>x<details>y</details>z</details>B":     "AB",
		"A <DETAILS>never closed":                              "A <DETAILS>never closed",
		"stray</details> text":                                 "stray</details> text",
		"<details>only this</details>":                         "<details>only this</details>",
	} {
		if got := visibleText(body); got != want {
			t.Errorf("visibleText(%q) = %q, want %q", body, got, want)
		}
	}
}
