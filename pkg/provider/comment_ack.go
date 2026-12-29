package provider

import "context"

// CommentAcknowledger is implemented by a ForgeProvider whose webhooks report
// every comment on a pull request by an id of its own, and that can mark one
// as seen. Its author then knows an agent has it before that agent answers.
type CommentAcknowledger interface {
	// AcknowledgeComment marks comment id on a pull request as seen. Marking
	// the same comment twice is not an error.
	AcknowledgeComment(ctx context.Context, repo string, pr int, id string) error
}
