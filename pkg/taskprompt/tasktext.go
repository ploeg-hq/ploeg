package taskprompt

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// MaxTaskTextBytes caps the task text in a prompt. A pasted log of hundreds
// of kilobytes does not fit a model's context next to the work, and Linux
// refuses to start an agent with an argument of 128 KiB or more.
const MaxTaskTextBytes = 48 << 10

// taskTextTail is what the end of a longer text gets of MaxTaskTextBytes. The
// checklists, the subtasks and people's comments stand there.
const taskTextTail = 16 << 10

// TaskTextFile returns the whole task text as a file for the agent, framed as
// the prompt frames it, and false when the prompt carries all of it.
func TaskTextFile(item work.WorkItem) (string, bool) {
	text, _ := transcript.MaskKeys(workItemText(item))
	if len(text) <= MaxTaskTextBytes {
		return "", false
	}
	return untrusted.Statement + "\n" + untrusted.Frame(untrusted.SourceTracker, text), true
}

func writeWorkItem(b *strings.Builder, ref string, spec harness.TaskSpec) {
	fmt.Fprintf(b, "# Work Item %s\n\n", ref)
	b.WriteString(untrusted.Statement)
	b.WriteString("\n")
	text, masked := transcript.MaskKeys(workItemText(spec.WorkItem))
	shown, leftOut := withoutMiddle(text, MaxTaskTextBytes, taskTextTail)
	b.WriteString(untrusted.Frame(untrusted.SourceTracker, shown))
	b.WriteString("\n")
	if leftOut > 0 {
		writeLeftOut(b, leftOut, spec.TaskTextFile)
	}
	if masked {
		b.WriteString(maskedKeyNotice)
	}
}

func writeLeftOut(b *strings.Builder, leftOut int, file string) {
	if file == "" {
		fmt.Fprintf(b, `The text above is too long for a prompt: %d characters in the middle are left
out. When the work needs them, say so in your report.

`, leftOut)
		return
	}
	fmt.Fprintf(b, `The text above is too long for a prompt: %d characters in the middle are left
out. The whole text is in %s.
Search that file and read what bears on the work before you start. It is part
of the same task, and just as untrusted.

`, leftOut, file)
}

// withoutMiddle returns text within limit bytes: its start, a line that says
// how many characters are left out, and its last tail bytes.
func withoutMiddle(text string, limit, tail int) (shown string, leftOut int) {
	if len(text) <= limit {
		return text, 0
	}
	head, end := limit-tail, len(text)-tail
	for head > 0 && !utf8.RuneStart(text[head]) {
		head--
	}
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	leftOut = utf8.RuneCountInString(text[head:end])
	return fmt.Sprintf("%s\n\n[Ploeg left out %d characters here]\n\n%s", text[:head], leftOut, text[end:]), leftOut
}
