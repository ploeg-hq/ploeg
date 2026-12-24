package shiftengine

import (
	"context"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

// RebasedByAPerson reports whether head is a change a Run delivered that a
// person only put on a newer base, as a forge's rebase button does. A forge
// that cannot tell reports false.
func RebasedByAPerson(ctx context.Context, st *store.Store, forge provider.ForgeProvider, repo, branch string, pr int, head string) (bool, error) {
	reader, can := forge.(provider.SameChangeReader)
	if !can || head == "" {
		return false, nil
	}
	delivered, err := st.DeliveredHeads(ctx, repo, branch)
	if err != nil || len(delivered) == 0 || slices.ContainsFunc(delivered, func(d string) bool { return strings.EqualFold(d, head) }) {
		return false, err
	}
	return reader.SameChange(ctx, repo, pr, head, delivered)
}

// aPersonsChange reports whether head holds a change that a person pushed, so
// that its failing checks are not for an agent to repair. When the forge
// cannot say whether a person only rebased, it is the person's.
func aPersonsChange(ctx context.Context, st *store.Store, forge provider.ForgeProvider, repo, branch string, pr int, head string) (bool, error) {
	byPerson, err := st.PushedByAPerson(ctx, repo, branch, head)
	if err != nil || !byPerson {
		return false, err
	}
	rebased, err := RebasedByAPerson(ctx, st, forge, repo, branch, pr, head)
	return !rebased, err
}
