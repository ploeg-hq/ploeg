package forgejo

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// RepositoryIsPrivate reads whether a repository is private.
func (p *Provider) RepositoryIsPrivate(ctx context.Context, repo string) (bool, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return false, fmt.Errorf("forgejo: repo %q must be owner/name", repo)
	}
	var repository struct {
		Private bool `json:"private"`
	}
	status, err := p.get(ctx, fmt.Sprintf("%s/api/v1/repos/%s/%s", strings.TrimRight(p.BaseURL, "/"), url.PathEscape(owner), url.PathEscape(name)), &repository)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("forgejo: visibility of %s: HTTP %d", repo, status)
	}
	return repository.Private, nil
}
