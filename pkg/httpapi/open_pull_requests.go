package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const openPullRequestsTimeout = 20 * time.Second

// pullRequestsBeside is what lists the open pull requests of an item's
// repository, and whether a writing Run of team is fitted beside them
// (ADR-0226). A prepare Run is not: its change is fixed (ADR-0194).
func (s *Server) pullRequestsBeside(team string, item work.WorkItem) (provider.PullRequestLister, bool) {
	if !s.FitOpenPullRequests[team] || item.Target == nil || item.PreparesRepository() {
		return nil, false
	}
	forge := item.Target.Forge
	if forge == "" && s.ClaimForges != nil {
		forge = s.ClaimForges.Default
	}
	lister, can := s.Forges[forge].(provider.PullRequestLister)
	return lister, can
}

// handleRunOpenPullRequests lists the open pull requests beside the one a
// writing Run works on, newest first. The Run's own pull request and those of
// other versions of its task are left out (ADR-0215).
func (s *Server) handleRunOpenPullRequests(w http.ResponseWriter, r *http.Request) {
	id, _, writes, err := s.Store.WorkItemOfRun(r.Context(), r.PathValue("token"))
	if err != nil {
		s.runError(w, err)
		return
	}
	item, err := s.Store.WorkItem(r.Context(), id)
	if err != nil {
		s.internalError(w, err)
		return
	}
	lister, can := s.pullRequestsBeside(item.Team, item)
	if !writes || !can {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), openPullRequestsTimeout)
	defer cancel()
	open, err := lister.ListOpenPullRequests(ctx, item.Target.Owner+"/"+item.Target.Repo)
	if err != nil {
		s.logger().Warn("open pull requests not listed", "work_item", id, "err", err)
		http.Error(w, "the forge did not list the open pull requests", http.StatusBadGateway)
		return
	}
	resp, err := s.besideRun(ctx, id, item, open)
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) besideRun(ctx context.Context, id int64, item work.WorkItem, open []provider.PullRequestSummary) (work.OpenPullRequestsResponse, error) {
	resp := work.OpenPullRequestsResponse{PullRequests: []work.OpenPullRequest{}}
	branches := make([]string, 0, len(open))
	for _, pr := range open {
		branches = append(branches, pr.HeadBranch)
	}
	owners, err := s.Store.OwnersOfBranches(ctx, id, branches)
	if err != nil {
		return resp, err
	}
	slices.SortFunc(open, func(a, b provider.PullRequestSummary) int { return b.Number - a.Number })
	own := work.Branch(item)
	for _, pr := range open {
		owner, known := owners[pr.HeadBranch]
		if pr.HeadBranch == own || known && owner.SameTask || pr.HeadBranch == "" || pr.FromFork {
			continue
		}
		if len(resp.PullRequests) == work.MaxOpenPullRequests {
			resp.Omitted++
			continue
		}
		beside := work.OpenPullRequest{Number: pr.Number, URL: pr.URL, Title: pr.Title, Branch: pr.HeadBranch, Base: pr.BaseBranch, Draft: pr.Draft}
		if known {
			beside.WorkItem = work.Reference(work.WorkItem{Provider: owner.Provider, ExternalID: owner.ExternalID})
		}
		resp.PullRequests = append(resp.PullRequests, beside)
	}
	return resp, nil
}

func validateFit(d *harness.Delivery) error {
	if d == nil || d.Fit == nil {
		return nil
	}
	if len(d.Fit.Beside) > work.MaxFitTrials || d.Fit.Untried < 0 {
		return fmt.Errorf("delivery.fit.beside takes at most %d pull requests", work.MaxFitTrials)
	}
	if len(d.Fit.Asked) > work.MaxFitTrials || slices.ContainsFunc(d.Fit.Asked, func(number int) bool { return number <= 0 }) {
		return fmt.Errorf("delivery.fit.asked takes at most %d pull request numbers", work.MaxFitTrials)
	}
	for _, b := range d.Fit.Beside {
		if b.Number <= 0 || b.Head == "" || len(b.Shared) > work.MaxFitPaths || len(b.Conflicts) > work.MaxFitPaths {
			return errors.New("each pull request in delivery.fit.beside needs a number and a head, and names a limited number of paths")
		}
	}
	return nil
}
