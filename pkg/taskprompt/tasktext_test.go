package taskprompt

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestALongTaskTextLosesItsMiddleAndSaysSo(t *testing.T) {
	key := "sk-live-" + strings.Repeat("4f9a8b7c", 5)
	spec := hostileSpec()
	spec.WorkItem.Description = "The start." + strings.Repeat("é", 40_000) + " API key: " + key + " " + strings.Repeat("é", 40_000) + "The end."
	whole, long := TaskTextFile(spec.WorkItem)
	if !long || strings.Contains(whole, key) || !strings.Contains(whole, "The start.") || !strings.Contains(whole, "The end.") {
		t.Errorf("the file with the whole text is missing something or carries the pasted key (long=%v)", long)
	}

	prompt := Compose(spec, true, "", false)
	if len(prompt) > MaxTaskTextBytes+32<<10 || !utf8.ValidString(prompt) {
		t.Errorf("the prompt is %d bytes, valid=%v", len(prompt), utf8.ValidString(prompt))
	}
	for _, want := range []string{"The start.", "The end.", "[Ploeg left out ", "say so in your report"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("a prompt without a file does not say %q", want)
		}
	}
	spec.TaskTextFile = "/scratch/task-text.md"
	for name, prompt := range map[string]string{"writer": Compose(spec, true, "", false), "planner": ComposePlanner(spec)} {
		if !strings.Contains(prompt, "The whole text is in /scratch/task-text.md.") {
			t.Errorf("the %s is not told where the whole text is", name)
		}
	}
}

func TestATaskTextThatFitsStaysWhole(t *testing.T) {
	spec := hostileSpec()
	if _, long := TaskTextFile(spec.WorkItem); long {
		t.Error("a short text got a file of its own")
	}
	if shown, leftOut := withoutMiddle(strings.Repeat("a", 10), 10, 4); leftOut != 0 || shown != strings.Repeat("a", 10) {
		t.Errorf("a text at the limit became %q, %d left out", shown, leftOut)
	}
	if shown, leftOut := withoutMiddle("abcdefghijk", 6, 2); leftOut != 5 || !strings.HasPrefix(shown, "abcd\n") || !strings.HasSuffix(shown, "\njk") {
		t.Errorf("a text above the limit became %q, %d left out", shown, leftOut)
	}
}
