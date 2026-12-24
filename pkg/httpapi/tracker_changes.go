package httpapi

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

// followEdit stores the priority, title and description a person changed on a
// tracker item Ploeg already took in, and the comments people wrote on it.
// The next Run is briefed with them and a running one reads on its board that
// its task changed (ADR-0124). A failed read leaves the Work Item as it was;
// the next change or assignment reads the item again.
func (s *Server) followEdit(ctx context.Context, name string, tp provider.TrackerProvider, ev provider.TrackerEvent) {
	follows, err := s.Store.FollowsTracker(ctx, name, ev.ExternalID)
	if err != nil {
		s.Log.Error("tracker edit not followed: work item read failed", "provider", name, "external_id", ev.ExternalID, "err", err)
		return
	}
	if !follows {
		return
	}
	item, err := tp.FetchItem(ctx, ev.ExternalID)
	if err != nil {
		s.Log.Warn("tracker edit not followed: tracker item read failed", "provider", name, "external_id", ev.ExternalID, "err", err)
		return
	}
	if err := readPeopleComments(ctx, tp, &item); err != nil {
		s.Log.Warn("tracker edit not followed: comments read failed", "provider", name, "external_id", ev.ExternalID, "err", err)
		return
	}
	changed, err := s.Store.RefreshFromTracker(ctx, item)
	if err != nil {
		s.Log.Error("tracker edit not followed", "provider", name, "external_id", ev.ExternalID, "err", err)
		return
	}
	if changed {
		s.Log.Info("work item follows its edited tracker item", "provider", name, "external_id", ev.ExternalID, "actor", ev.Actor)
	}
}

// answerFromTracker takes what people wrote on a tracker item since a Run
// asked a person as the answer to every question still waiting (ADR-0121),
// when the item is assigned to Ploeg again. A question nobody replied to
// stays open, and an answer given on the operator API first stands.
func (s *Server) answerFromTracker(ctx context.Context, name string, tp provider.TrackerProvider, ev provider.TrackerEvent) {
	reader, ok := tp.(provider.ReplyReader)
	if !ok {
		return
	}
	id, err := s.Store.TrackedWorkItem(ctx, name, ev.ExternalID)
	if errors.Is(err, store.ErrWorkItemNotFound) {
		return
	}
	if err != nil {
		s.Log.Error("tracker answer not read: work item read failed", "provider", name, "external_id", ev.ExternalID, "err", err)
		return
	}
	parked, ok, err := s.Store.ParkedOnQuestion(ctx, id)
	if err != nil {
		s.Log.Error("tracker answer not read: question read failed", "work_item", id, "err", err)
		return
	}
	if !ok || len(parked.Waiting) == 0 {
		return
	}
	comments, err := reader.PeopleComments(ctx, ev.ExternalID, parked.Since)
	if err != nil {
		s.Log.Warn("tracker answer not read: comments read failed; the question stays open", "work_item", id, "external_id", ev.ExternalID, "err", err)
		return
	}
	answer, authors := joinReplies(comments)
	if answer == "" {
		return
	}
	for _, question := range parked.Waiting {
		_, err := s.Store.AnswerQuestion(ctx, id, nil, store.QuestionAnswerCommand{
			Consumer: "webhook:" + name, CommandID: fmt.Sprintf("answer-%d-%s", id, question),
			Actor: store.TrackerActor(name + ":" + authors), QuestionID: question, Answer: answer})
		if err != nil {
			s.Log.Error("tracker answer not stored; the question stays open", "work_item", id, "question", question, "err", err)
			continue
		}
		s.Log.Info("question answered on the tracker", "work_item", id, "question", question, "by", authors)
	}
}

// maxTrackerAnswerRunes keeps an answer inside the briefing's budget for
// questions (boardview.QuestionsBudget), which leaves out what does not fit.
const maxTrackerAnswerRunes = 2000

func joinReplies(comments []provider.BoardComment) (text, authors string) {
	var texts, names []string
	seen := map[string]bool{}
	for _, c := range comments {
		reply := strings.TrimSpace(c.Text)
		if reply == "" {
			continue
		}
		texts = append(texts, reply)
		if c.Author != "" && !seen[c.Author] {
			seen[c.Author] = true
			names = append(names, c.Author)
		}
	}
	text = strings.Join(texts, "\n\n")
	if r := []rune(text); len(r) > maxTrackerAnswerRunes {
		text = string(r[:maxTrackerAnswerRunes]) + "…"
	}
	return text, strings.Join(names, ", ")
}
