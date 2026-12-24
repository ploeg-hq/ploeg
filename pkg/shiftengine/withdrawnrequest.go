package shiftengine

import (
	"context"
	"fmt"

	"github.com/ploeg-hq/ploeg/pkg/store"
)

const reasonRequestWithdrawn = "request_for_changes_withdrawn"

// closeForWithdrawnRequest closes a Shift that a request for changes opened
// once the person who asked has approved the pull request after all, and
// reports whether it did. The approval is for the code as it stands, so no
// writer may change it any more. The Work Item goes back to its review.
func (e *Engine) closeForWithdrawnRequest(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) (bool, error) {
	reviewer, err := e.Store.ReworkWithdrawnBy(ctx, si.ID)
	if err != nil || reviewer == "" {
		return false, err
	}
	message := fmt.Sprintf("%s asked for changes and then approved the pull request, so no agent changed it; a person is asked to merge", reviewer)
	return true, e.close(ctx, si, reasonRequestWithdrawn, message, false, reports)
}
