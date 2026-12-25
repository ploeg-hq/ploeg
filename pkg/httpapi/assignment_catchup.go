package httpapi

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

// settledWithdrawal is how old a withdrawal is before a list that names its
// item means it was assigned again: a list read right after the change may
// show the item as it was, and clocks differ. A younger one waits for the next
// read.
const settledWithdrawal = time.Minute

// CatchUpAssignments compares each routed Scope's assigned open items with
// the last list Ploeg read, and hands over an item that is new on the list
// and never reached Ploeg. A tracker gives up on a webhook ploegd does not
// answer, Vikunja within seconds, and then nothing else would start the
// work. An item that was taken back and assigned again since the last read is
// handed over too, and one that was taken back is withdrawn. The first read of a Scope only records what is assigned:
// those assignments are older than Ploeg's watch on the board, and starting
// them all would spend money nobody asked for.
func (s *Server) CatchUpAssignments(ctx context.Context) {
	if s.TrackerBindings == nil || s.TrackerBindings.Registry == nil {
		return
	}
	s.CatchUpReturnedBoards(ctx)
	s.catchUp(ctx, func(string) bool { return true }, false)
}

// CatchUpReturnedBoards does the same at once for the boards whose binding
// came back in force since the last call, for example because someone
// connected the forge again. ploegd heard of an assignment made in the
// meantime and could not act on it, so the person who made it still waits.
func (s *Server) CatchUpReturnedBoards(ctx context.Context) {
	if s.TrackerBindings == nil || s.TrackerBindings.Registry == nil {
		return
	}
	returned := s.TrackerBindings.Registry.TakeReturned()
	if len(returned) == 0 {
		return
	}
	s.catchUp(ctx, func(scope string) bool { return slices.Contains(returned, scope) }, true)
}

func (s *Server) catchUp(ctx context.Context, wanted func(scope string) bool, returned bool) {
	for name, scopes := range s.TrackerBindings.Registry.RoutedScopes(ctx) {
		tracker := s.Trackers[name]
		lister, ok := tracker.(provider.AssignmentLister)
		if !ok {
			continue
		}
		for _, scope := range scopes {
			if !wanted(scope) {
				continue
			}
			if err := s.catchUpScope(ctx, name, scope, tracker, lister, returned); err != nil {
				s.Log.Warn("assigned items not compared with the tracker; an assignment whose webhook was lost stays unseen until the next read",
					"provider", name, "scope", scope, "err", err)
			}
		}
	}
}

func (s *Server) catchUpScope(ctx context.Context, name, scope string, tracker provider.TrackerProvider, lister provider.AssignmentLister, returned bool) error {
	readAt := time.Now()
	events, err := lister.ListAssigned(ctx, scope)
	if errors.Is(err, provider.ErrNoCredentials) {
		return nil
	}
	if err != nil {
		return err
	}
	last, read, err := s.Store.LastAssignmentRead(ctx, name, scope)
	if err != nil {
		return err
	}
	var fresh, assigned []string
	for _, ev := range events {
		assigned = append(assigned, ev.ExternalID)
		if !slices.Contains(last.Assigned, ev.ExternalID) {
			fresh = append(fresh, ev.ExternalID)
		}
	}
	unreceived, err := s.Store.UnreceivedItems(ctx, name, fresh, last.At)
	if err != nil {
		return err
	}
	if !read {
		if len(unreceived) > 0 {
			s.Log.Info("items were assigned before Ploeg first read this board; assign them again to hand them over",
				"provider", name, "scope", scope, "external_ids", unreceived)
		}
		return s.Store.RecordAssignmentRead(ctx, name, scope, assigned, readAt)
	}
	if s.Connections != nil && len(fresh) > 0 && !returned {
		s.Connections.RecordDelivery(name, scope, len(unreceived) == 0)
	}
	unsettled, err := s.withdrawTakenBack(ctx, name, scope, tracker, last, assigned)
	if err != nil {
		return err
	}
	assigned = append(assigned, unsettled...)
	forget := func(externalID string) {
		assigned = slices.DeleteFunc(assigned, func(id string) bool { return id == externalID })
	}
	withdrawn, err := s.Store.WithdrawnByUnassignment(ctx, name, assigned)
	if err != nil {
		return err
	}
	for _, item := range withdrawn {
		switch {
		case item.At.After(readAt.Add(-settledWithdrawal)):
			forget(item.ExternalID)
		case item.At.After(last.At), slices.Contains(fresh, item.ExternalID):
			unreceived = append(unreceived, item.ExternalID)
		}
	}
	for _, ev := range events {
		if !slices.Contains(unreceived, ev.ExternalID) {
			continue
		}
		one := provider.OneRead(ctx)
		if takenBack(one, tracker, ev.ExternalID) {
			s.Log.Info("assigned when Ploeg read its board and taken back since; not handing it over",
				"provider", name, "scope", scope, "external_id", ev.ExternalID)
			forget(ev.ExternalID)
			continue
		}
		if returned {
			s.Log.Info("assigned while its board routed nothing; handing it over now",
				"provider", name, "scope", scope, "external_id", ev.ExternalID, "team", ev.Team)
		} else {
			s.Log.Warn("assignment never reached Ploeg by webhook; handing it over now",
				"provider", name, "scope", scope, "external_id", ev.ExternalID, "team", ev.Team)
		}
		if err := s.applyAssignment(one, name, tracker, ev); err != nil {
			s.Log.Error("ingest failed; the next read tries again", "provider", name, "external_id", ev.ExternalID, "err", err)
			forget(ev.ExternalID)
		}
	}
	return s.Store.RecordAssignmentRead(ctx, name, scope, assigned, readAt)
}

// withdrawTakenBack stops work a person took back without Ploeg hearing of it:
// an item that was assigned at the last read, is not on the list now, and that
// nobody started again in the operator consumer since. It returns the items it
// could not read or stop, for the next read to try again.
func (s *Server) withdrawTakenBack(ctx context.Context, name, scope string, tracker provider.TrackerProvider, last store.AssignmentRead, assigned []string) ([]string, error) {
	checker, ok := tracker.(provider.AssignmentChecker)
	if !ok {
		return nil, nil
	}
	gone := slices.DeleteFunc(slices.Clone(last.Assigned), func(id string) bool { return slices.Contains(assigned, id) })
	live, err := s.Store.LiveByAssignment(ctx, name, gone, last.At)
	if err != nil {
		return nil, err
	}
	var again []string
	for _, item := range live {
		back, err := checker.TakenBack(ctx, item.ExternalID)
		if err == nil && !back {
			continue
		}
		if err == nil {
			s.Log.Warn("an item was taken back and Ploeg never heard of it by webhook; withdrawing it now",
				"provider", name, "scope", scope, "external_id", item.ExternalID, "work_item", item.ID)
			_, _, err = s.withdraw(ctx, item.ID, nil, "webhook:"+name, store.CloseReasonWithdrawnUnassigned)
		}
		if err != nil {
			s.Log.Warn("an item that may be taken back was not checked or stopped; the next read tries again",
				"provider", name, "external_id", item.ExternalID, "err", err)
			again = append(again, item.ExternalID)
		}
	}
	return again, nil
}

// takenBack reports whether a person took an item back after its board was
// read. An item that cannot be read is not: handing it over reads it again and
// waits for the next read of the board when that fails too.
func takenBack(ctx context.Context, tracker provider.TrackerProvider, externalID string) bool {
	checker, ok := tracker.(provider.AssignmentChecker)
	if !ok {
		return false
	}
	back, err := checker.TakenBack(ctx, externalID)
	return err == nil && back
}
