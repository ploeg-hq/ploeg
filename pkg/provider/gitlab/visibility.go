package gitlab

import (
	"context"
	"fmt"
)

// RepositoryIsPrivate reads a project's visibility. A project that is
// internal shows to every account of the GitLab, so it is not private.
func (p *Provider) RepositoryIsPrivate(ctx context.Context, repo string) (bool, error) {
	if err := validRepo(repo); err != nil {
		return false, err
	}
	var project struct {
		Visibility string `json:"visibility"`
	}
	if err := p.getJSON(ctx, p.repositoryURL(repo, ""), &project); err != nil {
		return false, fmt.Errorf("gitlab: visibility of %s: %w", repo, err)
	}
	return project.Visibility == "private", nil
}
