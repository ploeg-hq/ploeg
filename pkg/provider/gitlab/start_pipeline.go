package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// StartCI starts a merge request pipeline with the account Ploeg acts as, by
// POST /projects/:id/merge_requests/:iid/pipelines. GitLab answers with a
// failed pipeline when that account may not read the CI configuration either.
func (p *Provider) StartCI(ctx context.Context, repo string, mr int) error {
	if err := validRepo(repo); err != nil {
		return err
	}
	if mr <= 0 {
		return fmt.Errorf("gitlab: merge request iid must be positive, got %d", mr)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.repositoryURL(repo, fmt.Sprintf("/merge_requests/%d/pipelines", mr)), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("gitlab: start a pipeline for %s!%d: %w", repo, mr, answeredStatus(resp.StatusCode))
	}
	var pipeline commitPipeline
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&pipeline); err != nil {
		return fmt.Errorf("gitlab: start a pipeline for %s!%d: %w", repo, mr, err)
	}
	if pipeline.Status == "failed" {
		return fmt.Errorf("gitlab: the pipeline started for %s!%d failed before it made a job", repo, mr)
	}
	return nil
}
