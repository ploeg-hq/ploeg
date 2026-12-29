package shiftengine

import (
	"context"
	"slices"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// handOver lets the agent a person chose go on with a Role whose Run ended
// stuck, in the same Round (ADR-0222). It reports false when a stuck Run has
// nobody to go on with it, or the person closed the task: the Shift then stops
// for a person, as every stuck Run did before.
func (e *Engine) handOver(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) bool {
	var roles []store.Role
	for _, r := range reports {
		if r.Shadow || r.Outcome != string(work.OutcomeStuck) {
			continue
		}
		if !r.HandsOver || r.Round != si.Round {
			return false
		}
		roles = append(roles, store.Role{Name: r.Role, Writes: r.Writes, Cap: e.capFor(si.Team, r.Role), Selection: e.selection(si.Team, r.Role)})
	}
	if len(roles) == 0 || e.closedTask(ctx, si) != nil {
		return false
	}
	if err := e.Store.HandOver(ctx, si.ID, si.Round, roles); err != nil {
		e.Log.Info("could not hand a stuck Role over; another evaluator may have", "shift", si.ID, "round", si.Round, "roles", len(roles), "err", err)
		return true
	}
	e.Log.Info("handed a stuck Role over to the agent chosen for it", "shift", si.ID, "work_item", si.WorkItemID, "round", si.Round, "roles", len(roles))
	return true
}

// takenOver reports whether another agent goes on with what r stopped at, so
// that agent speaks to people and not r.
func takenOver(r store.RunReport) bool { return r.HandsOver || r.HandedOver }

// withoutHandedOver leaves out Runs another agent took over: the rules about
// how a Shift went read that agent's report.
func withoutHandedOver(reports []store.RunReport) []store.RunReport {
	return slices.DeleteFunc(slices.Clone(reports), func(r store.RunReport) bool { return r.HandedOver })
}
