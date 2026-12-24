package vikunja

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// ListAssigned lists a project's open tasks that are assigned to a user in
// TeamMap. A task assigned to users of two Teams goes to the first one
// Vikunja lists. It reads until an empty page, because an instance may serve
// smaller pages than asked for.
func (p *Provider) ListAssigned(ctx context.Context, scopeID string) ([]provider.TrackerEvent, error) {
	if !p.configured() {
		return nil, fmt.Errorf("vikunja: %w", provider.ErrNoCredentials)
	}
	projectID, err := strconv.ParseInt(scopeID, 10, 64)
	if err != nil || projectID <= 0 {
		return nil, provider.NotFound(fmt.Errorf("vikunja: %q is not a project id", scopeID))
	}
	query := url.Values{"filter": {"done = false"}, "per_page": {strconv.Itoa(openItemsPerPage)}}
	var assigned []provider.TrackerEvent
	for page := 1; page <= provider.MaxAssignedPages; page++ {
		query.Set("page", strconv.Itoa(page))
		var tasks []assignedTask
		if err := p.do(ctx, http.MethodGet, projectTasksPath(projectID)+"?"+query.Encode(), nil, &tasks); err != nil {
			return nil, err
		}
		if len(tasks) == 0 {
			return assigned, nil
		}
		for _, t := range tasks {
			team, ok := p.teamOf(t)
			if !ok || t.ID <= 0 || t.Done || t.ProjectID != projectID {
				continue
			}
			assigned = append(assigned, p.assignment(t, team))
		}
	}
	return nil, fmt.Errorf("vikunja: %w", provider.ErrTooManyOpenItems(scopeID))
}

type assignedTask struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Priority    int    `json:"priority"`
	ProjectID   int64  `json:"project_id"`
	Done        bool   `json:"done"`
	Assignees   []struct {
		Username string `json:"username"`
	} `json:"assignees"`
}

func (p *Provider) teamOf(t assignedTask) (string, bool) {
	for _, a := range t.Assignees {
		if team, ok := p.TeamMap[strings.ToLower(a.Username)]; ok {
			return team, true
		}
	}
	return "", false
}

func (p *Provider) assignment(t assignedTask, team string) provider.TrackerEvent {
	id, scope := strconv.FormatInt(t.ID, 10), strconv.FormatInt(t.ProjectID, 10)
	return provider.TrackerEvent{
		Kind:       provider.TrackerAssigned,
		ExternalID: id,
		Team:       team,
		Scope:      provider.Scope{Kind: KindProject, ID: scope},
		Item: &work.WorkItem{
			Provider:      p.Name(),
			ExternalID:    id,
			Team:          team,
			Origin:        work.OriginAssignment,
			Priority:      t.Priority,
			Title:         t.Title,
			Description:   t.Description,
			URL:           p.TaskURL(id),
			ExternalScope: scope,
		},
	}
}
