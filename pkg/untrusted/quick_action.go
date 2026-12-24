package untrusted

import (
	"regexp"
	"strings"
)

// GitLab runs a line that starts with a slash and a command name, such as
// "/close", as a quick action of whoever posts it, after it has dropped every
// carriage return.
var quickAction = regexp.MustCompile(`(?m)^/[A-Za-z][A-Za-z0-9_-]*(?:[\s\v]|$)`)

// QuickAction returns the first line of text that GitLab could run as a quick
// action, and false when there is none. It knows no command names, so a new
// GitLab command is caught too.
func QuickAction(text string) (string, bool) {
	text = withoutCarriageReturns(text)
	at := quickAction.FindStringIndex(text)
	if at == nil {
		return "", false
	}
	line, _, _ := strings.Cut(text[at[0]:], "\n")
	return line, true
}

// WithoutQuickActions escapes the slash of every line GitLab could run as a
// quick action. Markdown renders the escaped slash as a plain one.
func WithoutQuickActions(text string) string {
	if _, found := QuickAction(text); !found {
		return text
	}
	return quickAction.ReplaceAllStringFunc(withoutCarriageReturns(text), func(command string) string {
		return `\` + command
	})
}

func withoutCarriageReturns(text string) string {
	return strings.ReplaceAll(text, "\r", "")
}
