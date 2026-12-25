package gitlab

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const developerAccess = 30

// tokenAccount matches the username GitLab gives the account behind a project
// or group access token, and the one it gives a service account nobody named.
var tokenAccount = regexp.MustCompile(`^(?:(?:project|group)_\d+_bot|service_account)(?:_|$)`)

// HasWriteAccess reads the login's membership of repo, inherited ones
// included, and counts Developer access or more as write access. GitLab's
// member search is fuzzy, so only an exact username match counts. The account
// behind an access token has none: a program such as a review bot acts through
// it, and its Developer access says nothing about a person.
func (p *Provider) HasWriteAccess(ctx context.Context, repo, login string) (bool, error) {
	if err := validRepo(repo); err != nil {
		return false, err
	}
	if tokenAccount.MatchString(strings.ToLower(login)) {
		return false, nil
	}
	target := fmt.Sprintf("%s/api/v4/projects/%s/members/all?query=%s&per_page=100", strings.TrimRight(p.BaseURL, "/"),
		url.PathEscape(repo), url.QueryEscape(login))
	var members []struct {
		Username    string `json:"username"`
		AccessLevel int    `json:"access_level"`
		State       string `json:"state"`
	}
	if err := p.getJSON(ctx, target, &members); err != nil {
		return false, fmt.Errorf("gitlab: members of %s matching %s: %w", repo, login, err)
	}
	for _, m := range members {
		if strings.EqualFold(m.Username, login) && m.AccessLevel >= developerAccess && (m.State == "" || m.State == "active") {
			return true, nil
		}
	}
	return false, nil
}
