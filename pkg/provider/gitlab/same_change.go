package gitlab

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// SameChange compares the patch ids GitLab keeps for the versions of a merge
// request, from GET /projects/:id/merge_requests/:iid/versions. A patch id
// covers the change and its context and not the commit it stands on.
func (p *Provider) SameChange(ctx context.Context, repo string, mr int, head string, earlier []string) (bool, error) {
	base, err := p.mergeRequestBase(repo, mr)
	if err != nil {
		return false, err
	}
	var versions []struct {
		Head    string `json:"head_commit_sha"`
		PatchID string `json:"patch_id_sha"`
	}
	if err := p.getJSON(ctx, fmt.Sprintf("%s/versions?per_page=%d", base, activityPageSize), &versions); err != nil {
		return false, fmt.Errorf("gitlab: versions of %s!%d: %w", repo, mr, err)
	}
	patchIDs := func(heads ...string) []string {
		var ids []string
		for _, v := range versions {
			if v.PatchID != "" && slices.ContainsFunc(heads, func(h string) bool { return strings.EqualFold(h, v.Head) }) {
				ids = append(ids, v.PatchID)
			}
		}
		return ids
	}
	known := patchIDs(earlier...)
	return slices.ContainsFunc(patchIDs(head), func(id string) bool { return slices.Contains(known, id) }), nil
}
