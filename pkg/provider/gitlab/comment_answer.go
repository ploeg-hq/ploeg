package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

const discussionPages = 20

// AnswerComments replies in the discussion each note stands in. GitLab gives a
// note that nobody replied to a discussion of its own, and the first reply
// turns it into a thread.
func (p *Provider) AnswerComments(ctx context.Context, repo string, mr int, answers []provider.CommentAnswer) ([]string, error) {
	base, err := p.mergeRequestBase(repo, mr)
	if err != nil {
		return nil, err
	}
	discussions, err := p.discussionsOf(ctx, base, answers)
	if err != nil {
		return nil, fmt.Errorf("gitlab: discussions of %s!%d: %w", repo, mr, err)
	}
	var answered []string
	var failed []error
	for _, a := range answers {
		discussion := discussions[a.CommentID]
		if discussion == "" {
			continue
		}
		if err := p.replyIn(ctx, base, discussion, a.Body); err != nil {
			failed = append(failed, fmt.Errorf("gitlab: answer under note %s on %s!%d: %w", a.CommentID, repo, mr, err))
			continue
		}
		answered = append(answered, a.CommentID)
	}
	return answered, errors.Join(failed...)
}

// discussionsOf finds the discussion of every note that gets an answer. GitLab
// lists the oldest discussion first and cannot look one up by a note.
func (p *Provider) discussionsOf(ctx context.Context, base string, answers []provider.CommentAnswer) (map[string]string, error) {
	missing := map[string]bool{}
	for _, a := range answers {
		missing[a.CommentID] = true
	}
	found := map[string]string{}
	for page := 1; page <= discussionPages && len(missing) > 0; page++ {
		var discussions []struct {
			ID    string `json:"id"`
			Notes []struct {
				ID int64 `json:"id"`
			} `json:"notes"`
		}
		if err := p.getJSON(ctx, fmt.Sprintf("%s/discussions?page=%d&per_page=%d", base, page, notesPerPage), &discussions); err != nil {
			return nil, err
		}
		for _, d := range discussions {
			for _, n := range d.Notes {
				if id := noteID(n.ID); missing[id] {
					found[id] = d.ID
					delete(missing, id)
				}
			}
		}
		if len(discussions) < notesPerPage {
			break
		}
	}
	return found, nil
}

func (p *Provider) replyIn(ctx context.Context, base, discussion, body string) error {
	payload, err := json.Marshal(map[string]string{"body": untrusted.WithoutQuickActions(body)})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/discussions/%s/notes", base, url.PathEscape(discussion)), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(snippet))
	}
	return nil
}
