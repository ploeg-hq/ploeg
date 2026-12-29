package provider

import "context"

// CommentAnswer is what Ploeg writes under one comment on a pull request.
// CommentID is the forge's own id for the comment, as ForgeEvent.ReviewID and
// ReviewComment.ID give it.
type CommentAnswer struct {
	CommentID string
	Body      string
}

// CommentAnswerer is implemented by a ForgeProvider that can write under a
// comment on a pull request, in the thread its author reads.
type CommentAnswerer interface {
	// AnswerComments writes each answer in the thread of its comment and
	// returns the ids of the comments it answered. A comment nobody finds any
	// more is left out and is no error. What failed is in the error, next to
	// the ids that did go through.
	AnswerComments(ctx context.Context, repo string, pr int, answers []CommentAnswer) ([]string, error)
}
