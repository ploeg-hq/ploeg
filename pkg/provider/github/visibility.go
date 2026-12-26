package github

import (
	"context"
	"fmt"
	"net/http"
)

// RepositoryIsPrivate reads whether a repository is private.
func (p *Provider) RepositoryIsPrivate(ctx context.Context, repo string) (bool, error) {
	base, owner, name, err := p.repoBase(repo)
	if err != nil {
		return false, err
	}
	var repository struct {
		Private bool `json:"private"`
	}
	if err := p.call(ctx, http.MethodGet, base, owner, name, nil, &repository); err != nil {
		return false, fmt.Errorf("github: visibility of %s: %w", repo, err)
	}
	return repository.Private, nil
}
