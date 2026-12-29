package httpapi

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// maxCommentsRunes caps what people's comments add to a Run's briefing, so a
// long discussion does not crowd the rest of it out.
const maxCommentsRunes = 6000

// readPeopleComments adds what people wrote in comments on a tracker item to
// its description, so a Run reads the whole task and work sent back with a
// comment says what is still missing. A tracker that cannot tell people's
// comments from Ploeg's own adds nothing.
func readPeopleComments(ctx context.Context, tp provider.TrackerProvider, item *work.WorkItem) error {
	reader, ok := tp.(provider.ReplyReader)
	if !ok {
		return nil
	}
	comments, err := reader.PeopleComments(ctx, item.ExternalID, time.Time{})
	if err != nil {
		return err
	}
	if quoted := quoteComments(comments, "What people wrote on the task, oldest first."); quoted != "" {
		item.Description = strings.TrimSpace(strings.TrimRight(item.Description, "\n") + "\n\n## Comments on the task\n\n" + quoted)
	}
	return nil
}

// quoteComments quotes the comments oldest first under lead. When they do not
// all fit, the oldest are left out and lead is followed by how many; the
// newest one is cut rather than left out.
func quoteComments(comments []provider.BoardComment, lead string) string {
	quoted, _ := quoteAnswerableComments(comments, lead)
	return quoted
}

// quoteAnswerableComments is quoteComments with the ids of the comments it
// quotes, for those that have one.
func quoteAnswerableComments(comments []provider.BoardComment, lead string) (string, []string) {
	var quoted, ids []string
	room, omitted := maxCommentsRunes, 0
	for i := len(comments) - 1; i >= 0; i-- {
		text := strings.TrimSpace(comments[i].Text)
		if text == "" {
			continue
		}
		runes := []rune(text)
		if len(runes) > room {
			if len(quoted) > 0 {
				omitted++
				room = 0
				continue
			}
			text = string(runes[:room]) + "…"
		}
		room -= min(len(runes), room)
		quoted = append(quoted, quoteComment(comments[i], text))
		if id := comments[i].ID; id != "" {
			ids = append(ids, id)
		}
	}
	if len(quoted) == 0 {
		return "", nil
	}
	slices.Reverse(ids)
	var b strings.Builder
	b.WriteString(lead)
	if omitted > 0 {
		fmt.Fprintf(&b, " %d earlier comment(s) are left out.", omitted)
	}
	for i := len(quoted) - 1; i >= 0; i-- {
		b.WriteString("\n\n" + quoted[i])
	}
	return b.String(), ids
}

func quoteComment(c provider.BoardComment, text string) string {
	author := c.Author
	if author == "" {
		author = "Someone"
	}
	if !c.At.IsZero() {
		author += ", " + c.At.UTC().Format("2006-01-02 15:04 UTC")
	}
	if c.ID != "" {
		author += ", comment " + c.ID
	}
	return author + ":\n\n> " + strings.ReplaceAll(text, "\n", "\n> ")
}
