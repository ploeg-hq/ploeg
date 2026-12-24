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
// its task changed (ADR-0124). A failed read leaves the Work Item as it was
// and is tried again soon.
func (s *Server) followEdit(ctx context.Context, name string, tp provider.TrackerProvider, ev provider.TrackerEvent) {
	if err := s.readEdit(ctx, name, tp, ev); err != nil {
		s.Log.Warn("tracker edit not followed yet; reading it again soon", "provider", name, "external_id", ev.ExternalID, "err", err)
		s.followEditLater(name, tp, ev)
	}
}

func (s *Server) followEditLater(name string, tp provider.TrackerProvider, ev provider.TrackerEvent) {
	s.readLater("edit "+name+" "+ev.ExternalID, func(ctx context.Context) error { return s.readEdit(ctx, name, tp, ev) })
}

// readEdit returns an error only where reading again may succeed.
func (s *Server) readEdit(ctx context.Context, name string, tp provider.TrackerProvider, ev provider.TrackerEvent) error {
	follows, err := s.Store.FollowsTracker(ctx, name, ev.ExternalID)
	if err != nil {
		return fmt.Errorf("work item read: %w", err)
	}
	if !follows {
		return nil
	}
	item, err := tp.FetchItem(ctx, ev.ExternalID)
	if errors.Is(err, provider.ErrNotFound) || errors.Is(err, provider.ErrNoCredentials) {
		s.Log.Warn("tracker edit not followed: tracker item read failed", "provider", name, "external_id", ev.ExternalID, "err", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("tracker item read: %w", err)
	}
	if err := readPeopleComments(ctx, tp, &item); err != nil {
		return fmt.Errorf("comments read: %w", err)
	}
	changed, err := s.Store.RefreshFromTracker(ctx, item)
	if err != nil {
		return fmt.Errorf("work item write: %w", err)
	}
	if changed {
		s.Log.Info("work item follows its edited tracker item", "provider", name, "external_id", ev.ExternalID, "actor", ev.Actor)
	}
	return nil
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

// premiseQuestion returns the premise check (ADR-0123) the tracker item's Work
// Item waits on a person for, nil when there is none.
func (s *Server) premiseQuestion(ctx context.Context, name, externalID string) *store.PremiseCheck {
	id, err := s.Store.TrackedWorkItem(ctx, name, externalID)
	if errors.Is(err, store.ErrWorkItemNotFound) {
		return nil
	}
	var asked *store.PremiseCheck
	if err == nil {
		asked, err = s.Store.PremiseQuestionOpen(ctx, id)
	}
	if err != nil {
		s.Log.Error("premise question not read; the agents are briefed without it", "provider", name, "external_id", externalID, "err", err)
		return nil
	}
	return asked
}

// notePremiseAnswer leaves the premise check's question and what people wrote
// on the tracker item since as one note for every agent. An answer such as
// "the second one" says nothing without its question, and the question is
// Ploeg's own comment, which the briefing leaves out.
func (s *Server) notePremiseAnswer(ctx context.Context, name string, tp provider.TrackerProvider, externalID string, id int64, asked *store.PremiseCheck) {
	reader, ok := tp.(provider.ReplyReader)
	if !ok || asked == nil || asked.CheckedAt == nil {
		return
	}
	comments, err := reader.PeopleComments(ctx, externalID, *asked.CheckedAt)
	if err != nil {
		s.Log.Warn("premise answer not read: comments read failed; the agents are briefed without it", "work_item", id, "external_id", externalID, "err", err)
		return
	}
	answer, authors := joinReplies(comments)
	if answer == "" {
		return
	}
	if _, err := s.Store.AddOperatorNote(ctx, id, nil, store.OperatorNoteCommand{
		Consumer: "webhook:" + name, CommandID: fmt.Sprintf("premise-answer-%d", id), Actor: store.TrackerActor(name + ":" + authors),
		Text: premiseAsked(*asked) + "\n\nThe answer: " + answer}); err != nil {
		s.Log.Error("premise answer not stored; the agents are briefed without it", "work_item", id, "err", err)
	}
}

func premiseAsked(check store.PremiseCheck) string {
	if check.Verdict == store.PremiseTooBig {
		return "Before the work started, Ploeg found it too big for one pull request and suggested this split: " + check.Question
	}
	return "Before the work started, Ploeg asked: " + check.Question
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
