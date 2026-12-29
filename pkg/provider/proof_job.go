package provider

import (
	"context"
	"errors"
	"io"
)

// ErrNoProofJob is returned by FindProofJob when CI on the commit has no job
// that shows the change: the repository does not take part.
var ErrNoProofJob = errors.New("the pull request's CI has no job that shows the change")

// ProofJob is the CI job that shows what a pull request changes (ADR-0217).
type ProofJob struct {
	ID    int64
	URL   string
	State CommitState
	// Waiting is true while the job waits for someone to start it.
	Waiting bool
}

// ProofJobRunner is implemented by a ForgeProvider that can start the CI job a
// repository keeps for showing its change, and read the files it leaves.
type ProofJobRunner interface {
	// FindProofJob reads the newest such job on the pull request head sha.
	FindProofJob(ctx context.Context, repo, sha string) (ProofJob, error)
	// StartProofJob starts the waiting job id, with Ploeg's own account. A job
	// someone else just started is returned as it is.
	StartProofJob(ctx context.Context, repo string, id int64) (ProofJob, error)
	// ProofFile opens the file at path among the job's artifacts. The caller
	// closes it.
	ProofFile(ctx context.Context, repo string, id int64, path string) (io.ReadCloser, error)
}
