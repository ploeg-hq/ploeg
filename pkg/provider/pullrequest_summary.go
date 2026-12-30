package provider

import (
	"context"
	"time"
)

// PullRequestSummary is what a forge lists about one pull request: enough
// for Ploeg to decide whether a Team explains it and to brief that Team
// (ADR-0109). Empty fields are facts the forge did not report.
type PullRequestSummary struct {
	Number int
	Title  string
	// Body is the description as its author wrote it, unrendered.
	Body string
	// Author is the forge login that opened the pull request.
	Author string
	Draft  bool
	// HeadBranch is the branch under review in the repository itself, and
	// HeadSHA its current commit.
	HeadBranch string
	HeadSHA    string
	BaseBranch string
	// URL is where a person reads the pull request.
	URL string
	// FromFork reports that the head branch lives in another repository, so
	// a Run cannot check it out by its name.
	FromFork bool
	// UpdatedAt is when the forge says the pull request last changed: a
	// push, a comment or an edit. Zero when it did not say.
	UpdatedAt time.Time
}

// ReviewThread is one conversation people or bots hold about a pull request's
// change, which somebody can mark as resolved. Comments are oldest first; the
// first one's author started it.
type ReviewThread struct {
	ID  string `json:"id"`
	URL string `json:"url,omitempty"`
	// Place is the part of the change it is about, empty for all of it.
	Place    string          `json:"place,omitempty"`
	Resolved bool            `json:"resolved,omitempty"`
	Comments []ThreadComment `json:"comments"`
}

// ThreadComment is one comment of a ReviewThread.
type ThreadComment struct {
	Author string `json:"author"`
	Body   string `json:"body"`
}

// Author is who started the thread.
func (t ReviewThread) Author() string {
	if len(t.Comments) == 0 {
		return ""
	}
	return t.Comments[0].Author
}

// ReviewThreadReader is implemented by a ForgeProvider that can read the
// review threads on a pull request with their text (ADR-0234), resolved ones
// included, oldest first. A comment nobody can resolve is no thread.
type ReviewThreadReader interface {
	ReviewThreads(ctx context.Context, repo string, pr int) ([]ReviewThread, error)
}

// PullRequestLister is implemented by a ForgeProvider that can list a
// repository's open pull requests and read one of them with its title and
// description (ADR-0109). A pull request from a fork is not the repository's
// own: it is never listed, and reading it by number sets FromFork.
type PullRequestLister interface {
	ListOpenPullRequests(ctx context.Context, repo string) ([]PullRequestSummary, error)
	// PullRequestSummary answers ErrNotFound when the forge has no such pull
	// request, or hides it from the credential.
	PullRequestSummary(ctx context.Context, repo string, pr int) (PullRequestSummary, error)
}
