package clickup

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	maxChecklistItems      = 100
	maxChecklistItemRunes  = 500
	maxNamedAttachments    = 20
	maxAttachmentNameRunes = 120
	maxFields              = 20
	maxFieldNameRunes      = 120
	maxFieldRunes          = 4000
	maxSubtasks            = 50
	maxTaskNameRunes       = 200
	maxLargerTaskRunes     = 6000
)

// writtenFieldTypes are the custom fields people write text in. Fields that
// hold amounts, people or contact details stay out.
var writtenFieldTypes = map[string]bool{"text": true, "short_text": true, "url": true}

// customField is a field a Workspace adds to its tasks. Value is absent while
// nobody filled it in, and its shape follows Type.
type customField struct {
	Name           string          `json:"name"`
	Type           string          `json:"type"`
	Value          json.RawMessage `json:"value"`
	HideFromGuests bool            `json:"hide_from_guests"`
}

// subtask is a task under another one, as include_subtasks=true returns it.
type subtask struct {
	Name   string `json:"name"`
	Status struct {
		Type string `json:"type"`
	} `json:"status"`
}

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

// text is what a person reads on a task: its description, the fields and
// checklists where acceptance criteria often stand, its subtasks and the names
// of its files. A Run gets no file, so it has to know that it misses one.
func (t task) text() string {
	return joined(firstNonEmpty(t.MarkdownDescription, t.Description, t.TextContent),
		fieldsText(lenient[customField](t.CustomFields)),
		checklistsText(lenient[checklist](t.Checklists)),
		subtasksText(lenient[subtask](t.Subtasks)),
		filesText(lenient[attachment](t.Attachments)))
}

// joined puts a blank line between the description and every extra that says
// something. A description without extras stays as it is.
func joined(description string, extras ...string) string {
	out := description
	for _, extra := range extras {
		if extra != "" {
			out = strings.TrimSpace(strings.TrimRight(out, "\n") + "\n\n" + extra)
		}
	}
	return out
}

// largerTaskText is the task a subtask belongs to. A subtask is often only a
// title, and what it means stands on the task above it. A larger task that
// cannot be read is left out, so it never fails the read of the task itself.
func (p *Provider) largerTaskText(ctx context.Context, t task) string {
	if t.Parent == nil || *t.Parent == "" || *t.Parent == t.ID {
		return ""
	}
	larger, err := p.readTask(ctx, *t.Parent)
	if err != nil {
		p.log().Warn("clickup larger task not read; the subtask is briefed without it", "task", t.ID, "parent", *t.Parent, "err", err)
		return ""
	}
	return joined(fmt.Sprintf("## The larger task this belongs to\n\nThis task is a subtask of %q. Do only this subtask; the larger task explains it:", oneLine(larger.Name, maxTaskNameRunes)),
		clippedText(strings.TrimSpace(larger.text()), maxLargerTaskRunes))
}

func fieldsText(fields []customField) string {
	var written []string
	for _, f := range fields {
		var value string
		if f.HideFromGuests || !writtenFieldTypes[f.Type] || json.Unmarshal(f.Value, &value) != nil || strings.TrimSpace(value) == "" {
			continue
		}
		if len(written) == maxFields {
			break
		}
		written = append(written, "**"+orElse(oneLine(f.Name, maxFieldNameRunes), "Field")+":**\n\n"+clippedText(strings.TrimSpace(value), maxFieldRunes))
	}
	if len(written) == 0 {
		return ""
	}
	return "## Fields on the task\n\n" + strings.Join(written, "\n\n")
}

func subtasksText(subtasks []subtask) string {
	if len(subtasks) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Subtasks of the task\n\nEach is a task of its own, which people can hand over separately.\n")
	for i, s := range subtasks {
		if i == maxSubtasks {
			fmt.Fprintf(&b, "\n- and %d more", len(subtasks)-maxSubtasks)
			break
		}
		mark := " "
		if s.Status.Type == "closed" || s.Status.Type == "done" {
			mark = "x"
		}
		fmt.Fprintf(&b, "\n- [%s] %s", mark, orElse(oneLine(s.Name, maxTaskNameRunes), "a subtask without a name"))
	}
	return b.String()
}

func clippedText(s string, limit int) string {
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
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
