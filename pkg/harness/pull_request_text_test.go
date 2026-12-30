package harness

import (
	"strings"
	"testing"
)

func TestPullRequestText(t *testing.T) {
	for name, c := range map[string]struct{ report, title, description string }{
		"both":                    {`{"title":" feat: x ","description":"## Problem\n\nNobody knew."}`, "feat: x", "## Problem\n\nNobody knew."},
		"in a Markdown fence":     {"```json\n{\"title\":\"feat: x\"}\n```", "feat: x", ""},
		"a line break inside":     {"{\"title\":\"feat: x\",\"description\":\"one\ntwo\"}", "feat: x", "one\ntwo"},
		"a title of two lines":    {`{"title":"feat: x\nand more"}`, "feat: x", ""},
		"another type":            {`{"title":7,"description":["a"]}`, "", ""},
		"neither":                 {`{"outcome":"stuck"}`, "", ""},
		"no report":               {``, "", ""},
		"longer than forges take": {`{"title":"` + strings.Repeat("a", 400) + `"}`, strings.Repeat("a", MaxPullRequestTitleLen), ""},
	} {
		title, description := PullRequestText([]byte(c.report))
		if name == "longer than forges take" {
			if len([]rune(title)) > MaxPullRequestTitleLen || !strings.HasPrefix(title, "aaa") {
				t.Errorf("%s: title of %d characters", name, len([]rune(title)))
			}
			continue
		}
		if title != c.title || description != c.description {
			t.Errorf("%s: %q and %q, want %q and %q", name, title, description, c.title, c.description)
		}
	}
}

func TestReadReportRefusesTextThatIsNoReport(t *testing.T) {
	if _, err := ReadReport([]byte("I am done.")); err == nil {
		t.Error("prose was read as a report")
	}
	if got, err := ReadReport([]byte("```json\n{\"outcome\":\"stuck\",\"stuckReason\":\"no access\"}\n```")); err != nil || got.StuckReason != "no access" {
		t.Errorf("a fenced report = %+v, %v", got, err)
	}
}
