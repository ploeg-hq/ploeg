package gitlab

import (
	"context"
	"fmt"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// ReviewThreads reads the discussions of a merge request that somebody can
// resolve, from GET /projects/:id/merge_requests/:iid/discussions page by
// page (ADR-0237). GitLab lists the oldest first. A comment outside a thread,
// and what GitLab itself notes, is left out.
func (p *Provider) ReviewThreads(ctx context.Context, repo string, mr int) ([]provider.ReviewThread, error) {
	base, err := p.mergeRequestBase(repo, mr)
	if err != nil {
		return nil, err
	}
	var out []provider.ReviewThread
	for page := 1; page <= discussionPages; page++ {
		var discussions []struct {
			ID    string `json:"id"`
			Notes []struct {
				mergeRequestNote
				Resolvable bool `json:"resolvable"`
			} `json:"notes"`
		}
		if err := p.getJSON(ctx, fmt.Sprintf("%s/discussions?page=%d&per_page=%d", base, page, notesPerPage), &discussions); err != nil {
			return nil, fmt.Errorf("gitlab: review threads of %s!%d: %w", repo, mr, err)
		}
		for _, d := range discussions {
			if len(d.Notes) == 0 || !d.Notes[0].Resolvable {
				continue
			}
			first := d.Notes[0]
			thread := provider.ReviewThread{ID: d.ID, Resolved: true,
				URL: fmt.Sprintf("%s/%s/-/merge_requests/%d#note_%d", strings.TrimRight(p.BaseURL, "/"), repo, mr, first.ID)}
			if place := first.Position.place(); place != nil {
				thread.Place = place.String()
			}
			for _, n := range d.Notes {
				if n.System {
					continue
				}
				thread.Resolved = thread.Resolved && (n.Resolved || !n.Resolvable)
				thread.Comments = append(thread.Comments, provider.ThreadComment{Author: n.Author.Username, Body: n.Body})
			}
			out = append(out, thread)
		}
		if len(discussions) < notesPerPage {
			return out, nil
		}
	}
	return nil, fmt.Errorf("gitlab: review threads of %s!%d: more than %d discussions", repo, mr, discussionPages*notesPerPage)
}
