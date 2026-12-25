package shiftengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func approvedWithLostRunner(t *testing.T, checks []provider.CommitCheck, changed ...string) (*unstartedCIForge, int64) {
	t.Helper()
	forge := &unstartedCIForge{ciForge: newCIForge()}
	for _, path := range changed {
		forge.paths.Paths = append(forge.paths.Paths, provider.ChangedPath{Path: path, Status: provider.PathModified})
	}
	e, _, id := ciEngine(t, 2, forge)
	forge.setCI(ciBase, provider.CommitCheck{Context: "unit", State: provider.CommitSuccess}, provider.CommitCheck{Context: "lint", State: provider.CommitSuccess})
	forge.setCI(ciHead, checks...)
	writeAndApprove(t, e, id, work.OutcomePROpened)
	if err := e.EvaluateItem(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	return forge, id
}

func lostUnitTests() provider.CommitCheck {
	return provider.CommitCheck{Context: "unit", State: provider.CommitFailure, LostByRunner: true, UpdatedAt: time.Now().Add(-time.Minute)}
}

func fixRounds(t *testing.T) int {
	t.Helper()
	n, err := testStore.PendingRuns(context.Background(), "bronze", "builder")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestARunnerThatFellOverCostsNoFixRound(t *testing.T) {
	forge, id := approvedWithLostRunner(t, []provider.CommitCheck{lostUnitTests()}, "src/cart.js")

	if n := fixRounds(t); n != 0 {
		t.Errorf("a runner that fell over spent a fix round (pending=%d)", n)
	}
	if got := itemState(t, id); got == "awaiting_review" || got == "needs_human" {
		t.Errorf("item state = %q while the job can still be re-run in the forge", got)
	}
	asks := forge.commentsMatching("Ploeg: CI on this pull request's head")
	if len(asks) != 1 || !strings.Contains(asks[0], `was ended by the forge or its runner, not by its own commands: "unit"`) || !strings.Contains(asks[0], "Re-run it here within") {
		t.Errorf("the pull request was not asked once to re-run the job: %q", asks)
	}
}

func TestARunnerThatFellOverHidesNoRealFailure(t *testing.T) {
	forge, _ := approvedWithLostRunner(t, []provider.CommitCheck{lostUnitTests(),
		{Context: "lint", State: provider.CommitFailure, UpdatedAt: time.Now().Add(-time.Minute)}}, "src/cart.js")

	if n := fixRounds(t); n != 1 {
		t.Errorf("a check that failed by itself opened no fix round next to a lost one (pending=%d)", n)
	}
	if asks := forge.commentsMatching("Ploeg: CI on this pull request's head"); len(asks) != 0 {
		t.Errorf("a person was asked to re-run CI that an agent is fixing: %q", asks)
	}
}

func TestARunnerThatCannotRunTheChangedConfigurationIsTheWritersToFix(t *testing.T) {
	if _, _ = approvedWithLostRunner(t, []provider.CommitCheck{lostUnitTests()}, ".gitlab-ci.yml"); fixRounds(t) != 1 {
		t.Error("a CI configuration that names an image no runner can start opened no fix round")
	}
}
