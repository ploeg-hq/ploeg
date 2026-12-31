package shiftengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/changeproof"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

// The change proof (ADR-0217) is the last step before a person is asked to
// review: the agents agree, the forge's CI passed, and only then does the
// repository's own CI job show the change, once, on the commit the person will
// read. It never decides whether the work is right and never holds a Shift
// longer than its wait.

// DefaultChangeProofWait is how long a Shift waits for the CI job that shows the
// change.
const DefaultChangeProofWait = 20 * time.Minute

// showChange records what shows the change on the pull request's head, and
// reports whether the Shift has to wait for it. Everything that goes wrong on
// the forge lets the Shift go on without: the person then reads why.
func (e *Engine) showChange(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) (wait bool, err error) {
	g, found, err := e.gatedPullRequest(ctx, si, reports)
	if err != nil || !found {
		return false, err
	}
	facts, err := g.forge.PullRequestFacts(ctx, g.repo, g.pr)
	if err != nil || facts.State != provider.PullRequestOpen || facts.HeadSHA == "" {
		e.Log.Debug("change proof: no open pull request to show", "shift", si.ID, "repo", g.repo, "pr", g.pr, "err", err)
		return false, nil
	}
	proof, known, err := e.Store.ChangeProof(ctx, si.ID, facts.HeadSHA)
	if err != nil {
		return false, err
	}
	if known && proof.Settled() {
		return false, nil
	}
	if !known {
		described, err := describedProof(ctx, g)
		if err != nil {
			e.Log.Warn("change proof: the pull request's description is unreadable", "shift", si.ID, "repo", g.repo, "pr", g.pr, "err", err)
		}
		if len(described.Criteria) == 0 {
			described.Criteria = reportedCriteria(reports)
		}
		proof = store.ChangeProof{ShiftID: si.ID, WorkItemID: si.WorkItemID, Forge: e.forgeID(g.target), Repo: g.repo, PullRequest: g.pr,
			HeadSHA: facts.HeadSHA, State: store.ChangeProofDescribed, Proof: described}
	}
	proof = e.followProofJob(ctx, g, proof)
	if proof.State == store.ChangeProofDescribed && proof.Proof.Empty() {
		return false, nil
	}
	if err := e.Store.SaveChangeProof(ctx, proof); err != nil {
		return false, err
	}
	if proof.Settled() {
		e.Log.Info("change proof settled", "shift", si.ID, "work_item", si.WorkItemID, "head", proof.HeadSHA, "state", string(proof.State), "reason", proof.Reason)
		return false, nil
	}
	e.Log.Debug("change proof: holding the shift", "shift", si.ID, "work_item", si.WorkItemID, "head", proof.HeadSHA, "job", proof.JobURL)
	return true, e.Store.MarkCIHeld(ctx, si.ID, proof.HeadSHA, si.Round)
}

// reportedCriteria is what the newest writing Run named as proof in its report
// (ADR-0234). The table in the description goes first: it is the repository's
// own, and its CI job looks for the same words.
func reportedCriteria(reports []store.RunReport) []changeproof.Criterion {
	for _, r := range slices.Backward(reports) {
		if !r.Writes || r.Shadow || len(r.DoneWhen) == 0 {
			continue
		}
		rows := make([]changeproof.Criterion, len(r.DoneWhen))
		for i, d := range r.DoneWhen {
			rows[i] = changeproof.Criterion{DoneWhen: d.Criterion, Proof: d.Proof, Where: d.Where}
		}
		return rows
	}
	return nil
}

func describedProof(ctx context.Context, g gatedPullRequest) (changeproof.Proof, error) {
	reader, can := g.forge.(provider.PullRequestChangeReader)
	if !can {
		return changeproof.Proof{}, nil
	}
	change, err := reader.PullRequestChange(ctx, g.repo, g.pr)
	return changeproof.Read(change.Body), err
}

// followProofJob reads how the job stands, and starts it when it waits for that.
// Each look finds the job again, because a new pipeline on the same commit
// replaces it.
func (e *Engine) followProofJob(ctx context.Context, g gatedPullRequest, p store.ChangeProof) store.ChangeProof {
	runner, can := g.forge.(provider.ProofJobRunner)
	if !can {
		return p
	}
	job, err := runner.FindProofJob(ctx, g.repo, p.HeadSHA)
	if errors.Is(err, provider.ErrNoProofJob) {
		return p
	}
	if err == nil && job.Waiting {
		p.JobID, p.JobURL = job.ID, job.URL
		if changes, readErr := changesCI(ctx, g); readErr == nil && changes {
			return missing(p, "the pull request changes the CI configuration, so Ploeg does not start the CI job that shows the change; a person can")
		} else if readErr != nil {
			err = readErr
		} else {
			job, err = runner.StartProofJob(ctx, g.repo, job.ID)
		}
	}
	if err != nil {
		e.Log.Warn("change proof: the job that shows the change is unreachable", "shift", p.ShiftID, "repo", g.repo, "head", p.HeadSHA, "err", err)
		return waitOrGiveUp(p, e.changeProofWait(), "Ploeg could not start or read the CI job that shows the change")
	}
	p.JobID, p.JobURL = job.ID, job.URL
	if job.State == provider.CommitPending {
		return waitOrGiveUp(p, e.changeProofWait(), "the CI job that shows the change was not done")
	}
	return e.readProofReport(ctx, runner, g.repo, p, job)
}

// changesCI reports whether the pull request changes the CI configuration. Its
// author could then have written the job that Ploeg's account would start.
func changesCI(ctx context.Context, g gatedPullRequest) (bool, error) {
	reader, can := g.forge.(provider.ChangedPathsReader)
	if !can {
		return true, nil
	}
	changed, err := reader.ChangedPaths(ctx, g.repo, g.pr)
	return changed.Truncated || slices.ContainsFunc(changed.Paths, changesCIConfiguration), err
}

func (e *Engine) changeProofWait() time.Duration {
	if e.ChangeProofWait > 0 {
		return e.ChangeProofWait
	}
	return DefaultChangeProofWait
}

func waitOrGiveUp(p store.ChangeProof, wait time.Duration, why string) store.ChangeProof {
	if p.Waited < wait {
		p.State = store.ChangeProofMaking
		return p
	}
	return missing(p, fmt.Sprintf("%s within %s", why, wait))
}

func missing(p store.ChangeProof, why string) store.ChangeProof {
	p.State, p.Reason = store.ChangeProofMissing, why
	return p
}

// readProofReport reads what the ended job left. A job that failed can still say
// why there is no film, and one that passed without a report had nothing to show.
func (e *Engine) readProofReport(ctx context.Context, runner provider.ProofJobRunner, repo string, p store.ChangeProof, job provider.ProofJob) store.ChangeProof {
	raw, err := proofReport(ctx, runner, repo, job.ID)
	if err == nil {
		p.Proof, err = p.Proof.WithReport(raw)
	}
	if err != nil {
		e.Log.Info("change proof: no usable report", "shift", p.ShiftID, "repo", repo, "job", job.URL, "err", err)
	}
	switch {
	case p.Proof.Showed():
		p.State = store.ChangeProofMade
		return p
	case p.Proof.Note != "":
		return missing(p, p.Proof.Note)
	case job.State != provider.CommitSuccess:
		return missing(p, "the CI job that shows the change failed")
	}
	return missing(p, "the CI job that shows the change left nothing to look at")
}

func proofReport(ctx context.Context, runner provider.ProofJobRunner, repo string, job int64) ([]byte, error) {
	file, err := runner.ProofFile(ctx, repo, job, changeproof.ReportPath)
	if err != nil {
		return nil, err
	}
	defer file.Close() //nolint:errcheck
	raw, err := io.ReadAll(io.LimitReader(file, changeproof.MaxReportBytes+1))
	if err == nil && len(raw) > changeproof.MaxReportBytes {
		err = fmt.Errorf("the report is larger than %d bytes", changeproof.MaxReportBytes)
	}
	return raw, err
}
