package provider

import (
	"context"
	"errors"
	"fmt"
)

// NewPullRequest is a pull request to open: Branch into Base of the same
// repository.
type NewPullRequest struct {
	Branch, Base, Title, Body string
}

// PullRequestOpener is implemented by a ForgeProvider that can open a pull
// request for a branch of the repository itself with the forge account Ploeg
// has, and name the address people open one at (ADR-0230).
type PullRequestOpener interface {
	PullRequestCloser
	AncestryReader
	PullRequestURL(ctx context.Context, repo string, pr int) (string, error)
	OpenPullRequest(ctx context.Context, repo string, pr NewPullRequest) (string, error)
}

// ErrNoSuchRef reports that the forge does not have a branch or commit it was
// asked to compare.
var ErrNoSuchRef = errors.New("the forge has no such branch or commit")

// ErrNothingPushed reports a branch that is not on the forge, or that holds no
// commit its base branch lacks.
var ErrNothingPushed = errors.New("the branch holds no commit that its base branch lacks")

// EnsurePullRequest returns the address of the open pull request on pr.Branch
// and opens one when there is none. A branch without a commit of its own is
// ErrNothingPushed.
func EnsurePullRequest(ctx context.Context, fp ForgeProvider, repo string, pr NewPullRequest) (string, error) {
	forge, can := fp.(PullRequestOpener)
	if !can {
		return "", fmt.Errorf("forge provider %s cannot open pull requests", fp.Name())
	}
	open, err := forge.OpenPullRequests(ctx, repo, pr.Branch)
	if err != nil {
		return "", err
	}
	if len(open) > 0 {
		return forge.PullRequestURL(ctx, repo, open[0])
	}
	merged, err := forge.IsAncestor(ctx, repo, pr.Branch, pr.Base)
	switch {
	case errors.Is(err, ErrNoSuchRef), err == nil && merged:
		return "", ErrNothingPushed
	case err != nil:
		return "", err
	}
	return forge.OpenPullRequest(ctx, repo, pr)
}
