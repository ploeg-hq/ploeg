package worktarget

import (
	"context"
	"slices"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/target"
)

// ReadinessView is a target's readiness as the operator API answers it.
type ReadinessView struct {
	// State is ready, not_ready, unknown, or unchecked when the gate has no
	// verdict yet.
	State            string     `json:"state"`
	Reasons          []string   `json:"reasons"`
	Reason           string     `json:"reason,omitempty"`
	PrepareAvailable bool       `json:"prepareAvailable"`
	CheckedAt        *time.Time `json:"checkedAt,omitempty"`
}

// View is a static or runtime Work Target as the operator API answers it;
// never a credential.
type View struct {
	Key           string             `json:"key"`
	Source        string             `json:"source"`
	State         string             `json:"state"`
	InvalidReason *string            `json:"invalidReason"`
	ShadowedBy    *store.StaticEntry `json:"shadowedBy,omitempty"`
	Connection    *string            `json:"connection"`
	Forge         string             `json:"forge"`
	Repository    string             `json:"repository"`
	RepositoryID  *string            `json:"repositoryId"`
	Branch        string             `json:"branch"`
	Label         string             `json:"label"`
	Revision      *int64             `json:"revision"`
	Readiness     ReadinessView      `json:"readiness"`
	CreatedBy     *string            `json:"createdBy"`
	CreatedAt     *time.Time         `json:"createdAt"`
	UpdatedBy     *string            `json:"updatedBy"`
	UpdatedAt     *time.Time         `json:"updatedAt"`
	RemovedAt     *time.Time         `json:"removedAt,omitempty"`
}

func readinessView(r store.TargetReadiness) ReadinessView {
	v := ReadinessView{Reasons: r.Reasons, Reason: r.Reason, PrepareAvailable: r.PrepareAvailable, CheckedAt: r.CheckedAt}
	if v.Reasons == nil {
		v.Reasons = []string{}
	}
	switch {
	case r.CheckedAt == nil && !r.Ready:
		v.State = "unchecked"
	case r.Ready:
		v.State = "ready"
	case r.Unknown:
		v.State = "unknown"
	default:
		v.State = "not_ready"
	}
	return v
}

func ptr[T any](v T) *T { return &v }

// RuntimeView is a runtime target as the operator API answers it.
func RuntimeView(t store.WorkTarget) View {
	v := View{Key: t.Key, Source: SourceRuntime, State: t.State, ShadowedBy: t.ShadowedBy, Connection: ptr(t.Connection),
		Forge: t.Forge, Repository: t.Repository, RepositoryID: ptr(t.RepositoryID), Branch: t.Branch, Label: t.Label,
		Revision: ptr(t.Revision), Readiness: readinessView(t.Readiness), CreatedBy: ptr(t.CreatedBy), UpdatedBy: ptr(t.UpdatedBy),
		RemovedAt: t.RemovedAt}
	if !t.CreatedAt.IsZero() {
		v.CreatedAt, v.UpdatedAt = ptr(t.CreatedAt), ptr(t.UpdatedAt)
	}
	if t.InvalidReason != "" {
		v.InvalidReason = ptr(t.InvalidReason)
	}
	return v
}

// List returns every static target and every live runtime target, static
// first, each sorted by key. visible filters by key; nil shows all. An active
// runtime target that was not ready when last inspected is viewed again
// (target.Gate.View), so a merged instruction file shows without waiting for
// the hourly reconcile; a forge that does not answer before ctx ends leaves
// the recorded readiness.
func (s *Service) List(ctx context.Context, visible func(key string) bool) []View {
	out := []View{}
	for _, k := range sortedKeys(s.Static) {
		if visible != nil && !visible(k) {
			continue
		}
		t := s.Static[k]
		v := View{Key: k, Source: SourceStatic, State: store.WorkTargetActive, Forge: s.staticForge(t),
			Repository: t.Owner + "/" + t.Repo, Branch: t.BaseBranch, Readiness: ReadinessView{State: "unchecked", Reasons: []string{}}}
		if verdict, seen := s.Gate.Verdict(k); seen {
			switch {
			case verdict.Ready:
				v.Readiness.State = "ready"
			case verdict.Unknown:
				v.Readiness.State, v.Readiness.Reason = "unknown", verdict.Reason
			default:
				v.Readiness.State, v.Readiness.Reason = "not_ready", verdict.Reason
				v.Readiness.Reasons, v.Readiness.PrepareAvailable = append([]string{}, verdict.Reasons...), verdict.PrepareAvailable()
			}
		}
		out = append(out, v)
	}
	live := slices.DeleteFunc(s.Live(), func(t store.WorkTarget) bool { return visible != nil && !visible(t.Key) })
	target.InspectEach(len(live), func(i int) { live[i].Readiness = s.currentReadiness(ctx, live[i]) })
	for _, t := range live {
		out = append(out, RuntimeView(t))
	}
	return out
}

func (s *Service) currentReadiness(ctx context.Context, t store.WorkTarget) store.TargetReadiness {
	if t.State != store.WorkTargetActive || t.Readiness.Ready || s.Gate == nil || ctx.Err() != nil {
		return t.Readiness
	}
	v := s.Gate.View(ctx, t.Key)
	if v.Unknown || ctx.Err() != nil {
		return t.Readiness
	}
	return inspected(v, s.now().UTC())
}

func inspected(v target.Readiness, at time.Time) store.TargetReadiness {
	return store.TargetReadiness{Ready: v.Ready, Reasons: v.Reasons, Reason: v.Reason, PrepareAvailable: v.PrepareAvailable(), CheckedAt: &at}
}
