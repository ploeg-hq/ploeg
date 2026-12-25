package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// mergedResult names the commit GitLab made to test head merged into its
// target branch, empty when it made none. A project with merged results
// pipelines runs CI on that commit and not on the head of the merge request,
// so the head carries no job. A pipeline of an older head does not count: the
// commit it ran on is not a child of head. A project that refuses one of the
// reads has no CI that Ploeg can see.
func (p *Provider) mergedResult(ctx context.Context, repo, head string) (string, error) {
	var requests []struct {
		IID int    `json:"iid"`
		SHA string `json:"sha"`
	}
	if known, err := p.readable(ctx, p.repositoryURL(repo, "/repository/commits/"+url.PathEscape(head)+"/merge_requests"), &requests); !known {
		return "", err
	}
	for _, request := range requests {
		if request.SHA != head {
			continue
		}
		result, err := p.resultPipelineCommit(ctx, repo, request.IID, head)
		if result != "" || err != nil {
			return result, err
		}
	}
	return "", nil
}

func (p *Provider) resultPipelineCommit(ctx context.Context, repo string, mr int, head string) (string, error) {
	var request struct {
		HeadPipeline struct {
			SHA string `json:"sha"`
		} `json:"head_pipeline"`
	}
	if known, err := p.readable(ctx, p.repositoryURL(repo, fmt.Sprintf("/merge_requests/%d", mr)), &request); !known {
		return "", err
	}
	result := request.HeadPipeline.SHA
	if result == "" || result == head {
		return "", nil
	}
	if merges, err := p.merges(ctx, repo, result, head); !merges {
		return "", err
	}
	return result, nil
}

// testedHead names the head a pipeline of a merge request judges. For a merged
// results pipeline that is the parent of the commit it ran on; for any other,
// and when GitLab does not answer, it is ran itself.
func (p *Provider) testedHead(ctx context.Context, repo string, mr int, ran string) string {
	if mr == 0 || ran == "" {
		return ran
	}
	var request struct {
		SHA string `json:"sha"`
	}
	if known, _ := p.readable(ctx, p.repositoryURL(repo, fmt.Sprintf("/merge_requests/%d", mr)), &request); !known || request.SHA == "" || request.SHA == ran {
		return ran
	}
	if merges, _ := p.merges(ctx, repo, ran, request.SHA); !merges {
		return ran
	}
	return request.SHA
}

// merges reports whether commit is a direct child of head.
func (p *Provider) merges(ctx context.Context, repo, commit, head string) (bool, error) {
	var made struct {
		Parents []string `json:"parent_ids"`
	}
	known, err := p.readable(ctx, p.repositoryURL(repo, "/repository/commits/"+url.PathEscape(commit)), &made)
	return known && slices.Contains(made.Parents, head), err
}

func (p *Provider) repositoryURL(repo, path string) string {
	return fmt.Sprintf("%s/api/v4/projects/%s%s", strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), path)
}

// readable reads target into out and reports whether GitLab gave it. A
// refusal or an unknown resource is not an error.
func (p *Provider) readable(ctx context.Context, target string, out any) (bool, error) {
	err := p.getJSON(ctx, target, out)
	var answered answeredStatus
	if errors.As(err, &answered) && (answered == http.StatusForbidden || answered == http.StatusNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("gitlab: read %s: %w", target, err)
	}
	return true, nil
}
