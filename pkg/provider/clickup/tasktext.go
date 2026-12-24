package clickup

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	maxChecklistItems      = 100
	maxChecklistItemRunes  = 500
	maxNamedAttachments    = 20
	maxAttachmentNameRunes = 120
)

// checklist is a named list of items to tick off on a task, as
// GET /task/{id} returns it.
type checklist struct {
	Name  string          `json:"name"`
	Items []checklistItem `json:"items"`
}

type checklistItem struct {
	Name     string `json:"name"`
	Resolved bool   `json:"resolved"`
}

// attachment is a file on a task. An image pasted into the description is
// one too.
type attachment struct {
	Title   string `json:"title"`
	Deleted bool   `json:"deleted"`
}

// text is what a person reads on a task: its description, its checklists,
// where acceptance criteria often stand, and the names of its files. A Run
// gets no file, so it has to know that it misses one.
func (t task) text() string {
	description := firstNonEmpty(t.MarkdownDescription, t.Description, t.TextContent)
	extras := strings.TrimSpace(checklistsText(lenient[checklist](t.Checklists)) + "\n\n" + filesText(lenient[attachment](t.Attachments)))
	if extras == "" {
		return description
	}
	return strings.TrimSpace(strings.TrimRight(description, "\n") + "\n\n" + extras)
}

// lenient reads a list of extras on a task. An entry in a shape Ploeg does
// not know is left out, so it can never fail the read of the task itself.
func lenient[T any](raw json.RawMessage) []T {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var out []T
	for _, entry := range entries {
		var v T
		if json.Unmarshal(entry, &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

func checklistsText(lists []checklist) string {
	var b strings.Builder
	room, omitted := maxChecklistItems, 0
	for _, list := range lists {
		if len(list.Items) == 0 {
			continue
		}
		if room > 0 {
			fmt.Fprintf(&b, "\n\n%s:\n", orElse(oneLine(list.Name, maxChecklistItemRunes), "Checklist"))
		}
		for _, item := range list.Items {
			if room == 0 {
				omitted++
				continue
			}
			room--
			mark := " "
			if item.Resolved {
				mark = "x"
			}
			fmt.Fprintf(&b, "\n- [%s] %s", mark, oneLine(item.Name, maxChecklistItemRunes))
		}
	}
	if b.Len() == 0 {
		return ""
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "\n- and %d more", omitted)
	}
	return "## Checklists on the task" + b.String()
}

func filesText(files []attachment) string {
	var names []string
	for _, f := range files {
		if !f.Deleted {
			names = append(names, "- "+orElse(oneLine(f.Title, maxAttachmentNameRunes), "a file without a name"))
		}
	}
	if len(names) == 0 {
		return ""
	}
	if more := len(names) - maxNamedAttachments; more > 0 {
		names = append(names[:maxNamedAttachments], fmt.Sprintf("- and %d more", more))
	}
	return "## Files on the task\n\nPeople attached these files to the task. Agents cannot open them here; a person can say in a comment what one shows, or add it to the Work Item as context.\n\n" + strings.Join(names, "\n")
}

func oneLine(s string, limit int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return string(r)
}

func orElse(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
