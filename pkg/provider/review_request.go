package provider

import "context"

// ReviewRequester is implemented by a ForgeProvider that can ask people for
// another review of a pull request. The forge then tells them in its own way,
// and lists the pull request as waiting for their review.
type ReviewRequester interface {
	RequestReview(ctx context.Context, repo string, pr int, reviewers []string) error
}
