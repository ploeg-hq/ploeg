package githubissues

import (
	"context"
	"fmt"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// ListAssigned lists a work-source repository's open issues that carry a
// Team's label or are assigned to a login in TeamMap. The label wins, because
// it names the Team.
func (p *Provider) ListAssigned(ctx context.Context, scopeID string) ([]provider.TrackerEvent, error) {
	var assigned []provider.TrackerEvent
	for page := 1; page <= provider.MaxAssignedPages; page++ {
		issues, more, err := p.openIssues(ctx, scopeID, page)
		if err != nil {
			return nil, err
		}
		for _, i := range issues {
			team, ok := p.teamOf(i)
			if !ok {
				continue
			}
			id := ExternalID(scopeID, i.Number)
			assigned = append(assigned, provider.TrackerEvent{
				Kind:       provider.TrackerAssigned,
				ExternalID: id,
				Team:       team,
				Scope:      provider.Scope{Kind: KindRepository, ID: scopeID},
				Item:       p.snapshot(i, scopeID, id, team),
			})
		}
		if !more {
			return assigned, nil
		}
	}
	return nil, fmt.Errorf("githubissues: %w", provider.ErrTooManyOpenItems(scopeID))
}

func (p *Provider) teamOf(i issue) (string, bool) {
	for _, l := range i.Labels {
		if team, ok := p.teamFromLabel(l.Name); ok {
			return team, true
		}
	}
	for _, a := range i.Assignees {
		if team, ok := p.TeamMap[strings.ToLower(a.Login)]; ok {
			return team, true
		}
	}
	return "", false
}
