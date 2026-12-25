package clickup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

var errOwnAccount = errors.New("clickup: the token's own account could not be read")

// ListAssigned lists a List's open tasks that are assigned to one of Ploeg's
// own accounts (ADR-0205): an extra agent or team account by name, or the
// account whose credential reads the List. A List bound through a
// store-backed connection is read with that connection's credential and
// answers for its own account (ADR-0207).
func (p *Provider) ListAssigned(ctx context.Context, listID string) ([]provider.TrackerEvent, error) {
	reader, own, bound := p, "", false
	if p.Connections != nil {
		if c, ok := p.Connections.BoundThrough(ctx, listID); ok {
			reader, own, bound = p.through(c), c.Agent, true
		}
	}
	if !reader.configured() {
		return nil, fmt.Errorf("clickup: %w", provider.ErrNoCredentials)
	}
	if !bound {
		own = p.ownID(ctx)
		if own == "" {
			return nil, errOwnAccount
		}
	}
	var assigned []provider.TrackerEvent
	for page := 1; page <= provider.MaxAssignedPages; page++ {
		tasks, more, err := reader.openTasks(ctx, listID, page)
		if err != nil {
			return nil, err
		}
		for _, t := range tasks {
			who, ok := p.assignedAgent(t, own)
			if !ok {
				continue
			}
			if bound {
				p.handed.Store(t.ID, listID)
			}
			assigned = append(assigned, p.assignment(t, listID, who))
		}
		if !more {
			return assigned, nil
		}
	}
	return nil, fmt.Errorf("clickup: %w", provider.ErrTooManyOpenItems(listID))
}

// StillAssigned reads whether a task is open and assigned to one of Ploeg's
// accounts now.
func (p *Provider) StillAssigned(ctx context.Context, externalID string) (bool, error) {
	t, err := p.via(ctx, externalID).readTask(ctx, externalID)
	if err != nil {
		return false, err
	}
	own := ""
	if p.Connections != nil {
		if c, ok := p.Connections.BoundThrough(ctx, t.List.ID); ok {
			own = c.Agent
		}
	}
	if own == "" {
		own = p.ownID(ctx)
	}
	_, assigned := p.assignedAgent(t, own)
	if !assigned && own == "" {
		return false, errOwnAccount
	}
	return assigned && !t.Archived && !t.closed(), nil
}

func (p *Provider) openTasks(ctx context.Context, listID string, page int) ([]task, bool, error) {
	var out struct {
		Tasks    []task `json:"tasks"`
		LastPage *bool  `json:"last_page"`
	}
	if err := p.do(ctx, http.MethodGet, openTasksPath(listID, page), nil, &out); err != nil {
		return nil, false, err
	}
	open := make([]task, 0, len(out.Tasks))
	for _, t := range out.Tasks {
		if t.ID != "" && !t.Archived && !t.closed() {
			open = append(open, t)
		}
	}
	return open, out.LastPage != nil && !*out.LastPage && len(out.Tasks) > 0, nil
}

func (p *Provider) assignedAgent(t task, own string) (string, bool) {
	for _, a := range t.Assignees {
		if p.isAgent(a.Username, a.Email) || p.isTeamAccount(a.Username, a.Email) || (own != "" && string(a.ID) == own) {
			return firstNonEmpty(a.Username, a.Email, string(a.ID)), true
		}
	}
	return "", false
}

func (p *Provider) assignment(t task, listID, who string) provider.TrackerEvent {
	team := p.DefaultTeam
	if mapped, ok := p.TeamMap[strings.ToLower(who)]; ok {
		team = mapped
	}
	return provider.TrackerEvent{
		Kind:       provider.TrackerAssigned,
		ExternalID: t.ID,
		Team:       team,
		Scope:      provider.Scope{Kind: KindList, ID: listID},
		Item: &work.WorkItem{
			Provider:      p.Name(),
			ExternalID:    t.ID,
			Team:          team,
			Origin:        work.OriginAssignment,
			Title:         t.Name,
			URL:           firstNonEmpty(t.URL, p.TaskURL(t.ID)),
			ExternalScope: listID,
		},
	}
}
