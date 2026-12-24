package httpapi

import (
	"context"
	"errors"
	"slices"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// CatchUpAssignments compares each routed Scope's assigned open items with
// the last list Ploeg read, and hands over an item that is new on the list
// and never reached Ploeg. A tracker gives up on a webhook ploegd does not
// answer, Vikunja within seconds, and then nothing else would start the
// work. The first read of a Scope only records what is assigned: those
// assignments are older than Ploeg's watch on the board, and starting them
// all would spend money nobody asked for.
func (s *Server) CatchUpAssignments(ctx context.Context) {
	if s.TrackerBindings == nil || s.TrackerBindings.Registry == nil {
		return
	}
	for name, scopes := range s.TrackerBindings.Registry.RoutedScopes(ctx) {
		tracker := s.Trackers[name]
		lister, ok := tracker.(provider.AssignmentLister)
		if !ok {
			continue
		}
		for _, scope := range scopes {
			if err := s.catchUpScope(ctx, name, scope, tracker, lister); err != nil {
				s.Log.Warn("assigned items not compared with the tracker; an assignment whose webhook was lost stays unseen until the next read",
					"provider", name, "scope", scope, "err", err)
			}
		}
	}
}

func (s *Server) catchUpScope(ctx context.Context, name, scope string, tracker provider.TrackerProvider, lister provider.AssignmentLister) error {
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
		return s.Store.RecordAssignmentRead(ctx, name, scope, assigned)
	}
	if s.Connections != nil && len(fresh) > 0 {
		s.Connections.RecordDelivery(name, scope, len(unreceived) == 0)
	}
	for _, ev := range events {
		if !slices.Contains(unreceived, ev.ExternalID) {
			continue
		}
		s.Log.Warn("assignment never reached Ploeg by webhook; handing it over now",
			"provider", name, "scope", scope, "external_id", ev.ExternalID, "team", ev.Team)
		if err := s.applyAssignment(ctx, name, tracker, ev); err != nil {
			s.Log.Error("ingest failed; the next read tries again", "provider", name, "external_id", ev.ExternalID, "err", err)
			assigned = slices.DeleteFunc(assigned, func(id string) bool { return id == ev.ExternalID })
		}
	}
	return s.Store.RecordAssignmentRead(ctx, name, scope, assigned)
}
