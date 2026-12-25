package provider

import (
	"context"
	"errors"
	"fmt"
)

// MaxAssignedPages bounds how many pages of open items one ListAssigned
// call reads. A Scope with more is an error, not a partial answer.
const MaxAssignedPages = 40

// AssignmentLister is implemented by a TrackerProvider that can list the
// open items of one Scope that are assigned to a Team now. Each event is the
// TrackerAssigned event the assignment's webhook would have carried, without
// an Actor or a time. Ploeg compares the list with what it received, so an
// assignment whose webhook was lost still becomes work.
//
// Only an assignment that names a Team counts: an item assigned to someone
// no Team lists is left out, also where the tracker's webhook would have sent
// it to the default Team.
type AssignmentLister interface {
	ListAssigned(ctx context.Context, scopeID string) ([]TrackerEvent, error)
}

// AssignmentChecker is implemented by an AssignmentLister that can read one
// item for whether a person took it back. An item that left the list of its
// Scope may also have been closed or moved, and handing over a long list takes
// minutes in which an item on it may be taken back.
type AssignmentChecker interface {
	// TakenBack reports whether an item is open and assigned to none of
	// Ploeg's accounts now.
	TakenBack(ctx context.Context, externalID string) (bool, error)
}

// ErrNoCredentials marks a read an adapter cannot do because it holds no API
// credential, which an installation that only receives webhooks may intend.
var ErrNoCredentials = errors.New("no API credentials configured")

// ErrTooManyOpenItems is the answer of an AssignmentLister for a Scope with
// more than MaxAssignedPages pages of open items.
func ErrTooManyOpenItems(scopeID string) error {
	return fmt.Errorf("scope %s has more than %d pages of open items", scopeID, MaxAssignedPages)
}
