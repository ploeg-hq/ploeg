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
