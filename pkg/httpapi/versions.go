package httpapi

import (
	"context"

	"github.com/ploeg-hq/ploeg/pkg/store"
)

// versionsActor is the audit actor of what Ploeg does to the versions of a
// decided task.
const versionsActor = "ploegd:versions"

// SupersededPullRequests is implemented by shiftengine.Engine.
type SupersededPullRequests interface {
	CloseSupersededPullRequest(ctx context.Context, workItemID, mergedID int64) store.VersionSuperseded
}

// SettleVersions withdraws the other versions of every task that is decided
// (ADR-0215). Once a person merged one version, the pull requests of the
// others are closed too. When the task was closed or taken back instead, they
// stay open: nobody chose between them.
func (s *Server) SettleVersions(ctx context.Context) {
	versions, err := s.Store.SupersededVersions(ctx)
	if err != nil {
		s.Log.Error("superseded versions read failed; the next sweep tries again", "err", err)
		return
	}
	for _, v := range versions {
		wd, _, err := s.withdraw(ctx, v.WorkItemID, nil, versionsActor, v.Reason)
		if err != nil {
			s.Log.Error("superseded version not withdrawn; the next sweep tries again", "work_item", v.WorkItemID, "reason", v.Reason, "err", err)
			continue
		}
		if !wd.Withdrawn || v.MergedID == 0 {
			continue
		}
		forge, ok := s.Engine.(SupersededPullRequests)
		if !ok {
			continue
		}
		closed := forge.CloseSupersededPullRequest(ctx, v.WorkItemID, v.MergedID)
		if err := s.Store.RecordVersionSuperseded(ctx, closed); err != nil {
			s.Log.Error("version_superseded not audited", "work_item", v.WorkItemID, "err", err)
		}
	}
}

// withdrawVersions stops the unfinished versions of a tracker task a person
// took back from Ploeg, whatever state its first version is in.
func (s *Server) withdrawVersions(ctx context.Context, first int64, actor, reason string) error {
	ids, err := s.Store.UnfinishedVersions(ctx, first)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, _, err := s.withdraw(ctx, id, nil, actor, reason); err != nil {
			return err
		}
	}
	return nil
}
