package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var _ provider.ProofJobRunner = (*Provider)(nil)

type job struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	WebURL string `json:"web_url"`
}

func (j job) proof() provider.ProofJob {
	state, known := pipelineState(j.Status)
	if !known {
		state = provider.CommitPending
		if j.Status == "skipped" {
			state = provider.CommitError
		}
	}
	return provider.ProofJob{ID: j.ID, URL: j.WebURL, State: state, Waiting: j.Status == "manual"}
}

// FindProofJob finds the newest job named ProofJobName on sha, or on the merged
// result GitLab tests for it.
func (p *Provider) FindProofJob(ctx context.Context, repo, sha string) (provider.ProofJob, error) {
	if err := validRepo(repo); err != nil {
		return provider.ProofJob{}, err
	}
	if p.ProofJobName == "" {
		return provider.ProofJob{}, provider.ErrNoProofJob
	}
	id, err := p.proofJobOn(ctx, repo, sha)
	if err != nil {
		return provider.ProofJob{}, err
	}
	if id == 0 {
		tested, err := p.mergedResult(ctx, repo, sha)
		if err != nil {
			return provider.ProofJob{}, err
		}
		if tested != "" {
			if id, err = p.proofJobOn(ctx, repo, tested); err != nil {
				return provider.ProofJob{}, err
			}
		}
	}
	if id == 0 {
		return provider.ProofJob{}, provider.ErrNoProofJob
	}
	j, err := p.readJob(ctx, repo, id)
	return j.proof(), err
}

func (p *Provider) proofJobOn(ctx context.Context, repo, sha string) (int64, error) {
	statuses, err := p.commitStatuses(ctx, repo, sha)
	if err != nil {
		return 0, err
	}
	for _, st := range latestPerCheck(statuses) {
		if page := jobPage.FindStringSubmatch(st.TargetURL); st.Name == p.ProofJobName && page != nil {
			return strconv.ParseInt(page[1], 10, 64)
		}
	}
	return 0, nil
}

// StartProofJob presses play on a manual job by
// POST /projects/:id/jobs/:job_id/play. When two sweeps press at once GitLab
// refuses the second, which then finds the job started.
func (p *Provider) StartProofJob(ctx context.Context, repo string, id int64) (provider.ProofJob, error) {
	if err := validRepo(repo); err != nil {
		return provider.ProofJob{}, err
	}
	played, err := p.play(ctx, repo, id)
	if err == nil {
		return played.proof(), nil
	}
	if found, readErr := p.readJob(ctx, repo, id); readErr == nil && !found.proof().Waiting {
		return found.proof(), nil
	}
	return provider.ProofJob{}, fmt.Errorf("gitlab: start job %d of %s: %w", id, repo, err)
}

func (p *Provider) play(ctx context.Context, repo string, id int64) (job, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.repositoryURL(repo, fmt.Sprintf("/jobs/%d/play", id)), nil)
	if err != nil {
		return job{}, err
	}
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return job{}, err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return job{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return job{}, answeredStatus(resp.StatusCode)
	}
	var played job
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&played)
	return played, err
}

func (p *Provider) readJob(ctx context.Context, repo string, id int64) (job, error) {
	var j job
	if err := p.getJSON(ctx, p.repositoryURL(repo, fmt.Sprintf("/jobs/%d", id)), &j); err != nil {
		return job{}, fmt.Errorf("gitlab: read job %d of %s: %w", id, repo, err)
	}
	return j, nil
}

// ProofFile opens one file of a job's artifacts by
// GET /projects/:id/jobs/:job_id/artifacts/*path. GitLab may send it from its
// object storage, which does not get the token.
func (p *Provider) ProofFile(ctx context.Context, repo string, id int64, path string) (io.ReadCloser, error) {
	if err := validRepo(repo); err != nil {
		return nil, err
	}
	if path == "" || strings.ContainsAny(path, "?#%\\") || strings.Contains(path, "..") {
		return nil, fmt.Errorf("gitlab: %.80q is no path of an artifact", path)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.repositoryURL(repo, fmt.Sprintf("/jobs/%d/artifacts/%s", id, path)), nil)
	if err != nil {
		return nil, err
	}
	if err := p.authorize(req); err != nil {
		return nil, err
	}
	resp, err := p.withoutTokenElsewhere().Do(req)
	if err != nil {
		return nil, fmt.Errorf("gitlab: %s of job %d of %s: %w", path, id, repo, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("gitlab: %s of job %d of %s: %w", path, id, repo, answeredStatus(resp.StatusCode))
	}
	return resp.Body, nil
}
