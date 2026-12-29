package provider

import (
	"context"
	"errors"
	"fmt"
)

// ReviewRequester is implemented by a ForgeProvider that can ask people for
// another review of a pull request. The forge then tells them in its own way,
// and lists the pull request as waiting for their review.
type ReviewRequester interface {
	RequestReview(ctx context.Context, repo string, pr int, reviewers []string) error
}

// EachReviewer asks every reviewer and reports who could not be asked. One a
// forge refuses keeps nobody else from being asked.
func EachReviewer(reviewers []string, ask func(reviewer string) error) error {
	var refused []error
	for _, reviewer := range reviewers {
		if err := ask(reviewer); err != nil {
			refused = append(refused, fmt.Errorf("review request to %s: %w", reviewer, err))
		}
	}
	return errors.Join(refused...)
}
